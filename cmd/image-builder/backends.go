// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/spf13/cobra"

	"github.com/HeimdallOS/image-builder/internal/runner/docker"
	"github.com/HeimdallOS/image-builder/internal/runner/kube"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/internal/signing"
	"github.com/HeimdallOS/image-builder/internal/store"
	"github.com/HeimdallOS/image-builder/internal/upload"
)

type s3Flags struct {
	endpoint string
	bucket   string
	region   string
	insecure bool
}

func (f *s3Flags) register(cmd *cobra.Command) {
	fs := cmd.Flags()
	fs.StringVar(&f.endpoint, "s3-endpoint", "", "S3-compatible object store for recipes and images, as host:port; the keys come from AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
	fs.StringVar(&f.bucket, "s3-bucket", "", "bucket in the object store")
	fs.StringVar(&f.region, "s3-region", "", "region of the bucket, if the object store needs one")
	fs.BoolVar(&f.insecure, "s3-insecure", false, "reach the object store over plain HTTP")
}

type kubeFlags struct {
	namespace        string
	callbackURL      string
	uploaderImage    string
	secureBootSecret string
	cpu              string
	memory           string
	ephemeralStorage string
}

func (f *kubeFlags) register(cmd *cobra.Command) {
	fs := cmd.Flags()
	fs.StringVar(&f.namespace, "job-namespace", os.Getenv("POD_NAMESPACE"), "namespace of the build Jobs; defaults to the namespace of the service")
	fs.StringVar(&f.callbackURL, "callback-url", "", "internal URL of the service that build Jobs upload to, such as http://image-builder.ns.svc:8081")
	fs.StringVar(&f.uploaderImage, "uploader-image", "", "image-builder image that uploads the build output from the Job")
	fs.StringVar(&f.secureBootSecret, "secureboot-secret", "", "Secret with the Secure Boot keys; empty disables Secure Boot images")
	fs.StringVar(&f.cpu, "job-cpu", "2", "CPU request and limit of the imager container")
	fs.StringVar(&f.memory, "job-memory", "4Gi", "memory request and limit of the imager container")
	fs.StringVar(&f.ephemeralStorage, "job-ephemeral-storage", "10Gi", "ephemeral storage request and limit of the imager container")
}

// newStore returns the object store selected by the flags: S3 if an
// endpoint is set, otherwise a directory.
func (f *serveFlags) newStore(ctx context.Context) (service.Store, error) {
	switch {
	case f.s3.endpoint != "":
		return store.NewS3(ctx, store.S3Config{Endpoint: f.s3.endpoint, Bucket: f.s3.bucket, Region: f.s3.region, Insecure: f.s3.insecure})
	case f.storeDir != "":
		return store.NewDir(f.storeDir)
	default:
		return nil, errors.New("set --s3-endpoint or --store-dir: the service needs a place for recipes and images")
	}
}

// newSigner returns the signer selected by --signing, or nil for none.
func (f *serveFlags) newSigner() (service.Signer, error) {
	switch f.signing {
	case "key":
		if _, err := os.Stat(f.signingKey); err != nil {
			return nil, fmt.Errorf("--signing=key needs the cosign key at %s; create the Secret with the key, or start with --signing=none: %w", f.signingKey, err)
		}

		return signing.NewKeyed(f.cosign, f.signingKey), nil
	case "keyless":
		return signing.NewKeyless(f.cosign), nil
	case "none":
		return nil, nil
	default:
		return nil, fmt.Errorf("--signing=%s is unknown; use key, keyless or none", f.signing)
	}
}

// newRunner returns the runner selected by --builder and whether it has
// Secure Boot keys.
func (f *serveFlags) newRunner(receiver *upload.Receiver) (service.Runner, bool, error) {
	switch f.builder {
	case "docker":
		return &docker.Runner{SecureBootDir: f.secureBootDir}, f.secureBootDir != "", nil
	case "kubernetes":
		cfg, err := f.kubeConfig()
		if err != nil {
			return nil, false, err
		}

		return kube.New(cfg, receiver), f.kube.secureBootSecret != "", nil
	default:
		return nil, false, fmt.Errorf("--builder=%s is unknown; use kubernetes or docker", f.builder)
	}
}

func (f *serveFlags) kubeConfig() (kube.Config, error) {
	if f.kube.namespace == "" || f.kube.callbackURL == "" || f.kube.uploaderImage == "" {
		return kube.Config{}, errors.New("--builder=kubernetes needs --job-namespace, --callback-url and --uploader-image")
	}

	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return kube.Config{}, fmt.Errorf("reading the in-cluster Kubernetes configuration: %w", err)
	}

	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return kube.Config{}, fmt.Errorf("creating the Kubernetes client: %w", err)
	}

	resources, err := f.kube.resources()
	if err != nil {
		return kube.Config{}, err
	}

	return kube.Config{
		Client:           client,
		Namespace:        f.kube.namespace,
		CallbackURL:      f.kube.callbackURL,
		UploaderImage:    f.kube.uploaderImage,
		SecureBootSecret: f.kube.secureBootSecret,
		Resources:        resources,
		Timeout:          f.buildTimeout,
	}, nil
}

// resources sets requests equal to limits, so a build gets what it asked
// for and the scheduler does not overcommit the node.
func (f *kubeFlags) resources() (corev1.ResourceRequirements, error) {
	list := corev1.ResourceList{}

	for name, value := range map[corev1.ResourceName]string{
		corev1.ResourceCPU:              f.cpu,
		corev1.ResourceMemory:           f.memory,
		corev1.ResourceEphemeralStorage: f.ephemeralStorage,
	} {
		q, err := resource.ParseQuantity(value)
		if err != nil {
			return corev1.ResourceRequirements{}, fmt.Errorf("%s quantity %q: %w", name, value, err)
		}

		list[name] = q
	}

	return corev1.ResourceRequirements{Requests: list, Limits: list}, nil
}
