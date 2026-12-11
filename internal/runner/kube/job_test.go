// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package kube

import (
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/HeimdallOS/image-builder/internal/service"
)

func TestJobRunsWithoutCredentials(t *testing.T) {
	r := New(Config{Namespace: "ns", CallbackURL: "http://svc:8081", UploaderImage: "uploader", Timeout: time.Minute}, nil)
	job := r.job(service.Build{ID: "abc", Imager: "imager@sha256:x", Args: []string{"iso"}, SourceDateEpoch: 42}, "token")
	pod := job.Spec.Template.Spec

	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("the build pod mounts a service account token")
	}

	if *job.Spec.BackoffLimit != 0 || *job.Spec.ActiveDeadlineSeconds != 60 {
		t.Errorf("backoff %d, deadline %d; want no retries and the build timeout", *job.Spec.BackoffLimit, *job.Spec.ActiveDeadlineSeconds)
	}

	for _, v := range pod.Volumes {
		if v.Secret != nil {
			t.Errorf("a build without Secure Boot mounts Secret %s", v.Secret.SecretName)
		}
	}

	upload := pod.Containers[0]
	if !slices.Contains(upload.Command, "--url=http://svc:8081/uploads/abc") {
		t.Errorf("upload command %v does not post to the build's endpoint", upload.Command)
	}
}

func TestSecureBootBuildMountsTheKeysIntoTheImagerOnly(t *testing.T) {
	r := New(Config{SecureBootSecret: "sb-keys", Timeout: time.Minute}, nil)
	pod := r.job(service.Build{ID: "abc", SecureBoot: true}, "token").Spec.Template.Spec

	hasMount := func(mounts []string) bool { return slices.Contains(mounts, "/secureboot") }

	if !hasMount(mountPaths(pod.InitContainers[0].VolumeMounts)) {
		t.Error("the imager does not get the Secure Boot keys")
	}

	if hasMount(mountPaths(pod.Containers[0].VolumeMounts)) {
		t.Error("the upload container gets the Secure Boot keys")
	}
}

func mountPaths(mounts []corev1.VolumeMount) []string {
	paths := make([]string, 0, len(mounts))

	for _, m := range mounts {
		paths = append(paths, m.MountPath)
	}

	return paths
}
