// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package kube

import (
	"strconv"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/HeimdallOS/image-builder/internal/service"
)

const (
	imagerContainer = "imager"
	uploadContainer = "upload"
	outVolume       = "out"
	tmpVolume       = "tmp"
	secureBootVol   = "secureboot"
	// uploaderUser is the non-root user of the image-builder image.
	uploaderUser = 65532
)

// uploadResources are enough to stream a file over the network; a quota
// in the namespace may require them to be set.
var uploadResources = corev1.ResourceRequirements{
	Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
	Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
}

// job returns the Job that runs one build.
func (r *Runner) job(b service.Build, token string) *batchv1.Job {
	deadline := int64(r.cfg.Timeout.Seconds())
	ttl := int32(finishedJobTTL.Seconds())
	noRetries := int32(0)
	noToken := false

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "image-build-" + b.ID,
			Labels: map[string]string{"app.kubernetes.io/name": "image-builder", "app.kubernetes.io/component": "build"},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &noRetries,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"app.kubernetes.io/name": "image-builder", "app.kubernetes.io/component": "build"},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &noToken,
					SecurityContext: &corev1.PodSecurityContext{
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					EnableServiceLinks: &noToken,
					InitContainers:     []corev1.Container{r.imagerContainer(b)},
					Containers:         []corev1.Container{r.uploadContainer(b, token)},
					Volumes:            r.volumes(b),
				},
			},
		},
	}
}

func (r *Runner) imagerContainer(b service.Build) corev1.Container {
	mounts := []corev1.VolumeMount{
		{Name: outVolume, MountPath: "/out"},
		{Name: tmpVolume, MountPath: "/tmp"},
	}

	if b.SecureBoot {
		mounts = append(mounts, corev1.VolumeMount{Name: secureBootVol, MountPath: "/secureboot", ReadOnly: true})
	}

	return corev1.Container{
		Name:         imagerContainer,
		Image:        b.Imager,
		Args:         b.Args,
		Env:          []corev1.EnvVar{{Name: "SOURCE_DATE_EPOCH", Value: strconv.FormatInt(b.SourceDateEpoch, 10)}},
		VolumeMounts: mounts,
		Resources:    r.cfg.Resources,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"CHOWN", "DAC_OVERRIDE", "FOWNER"}},
		},
	}
}

func (r *Runner) uploadContainer(b service.Build, token string) corev1.Container {
	return corev1.Container{
		Name:    uploadContainer,
		Image:   r.cfg.UploaderImage,
		Command: []string{"/image-builder", "upload", "--dir=/out", "--url=" + r.cfg.CallbackURL + "/uploads/" + b.ID},
		// The token is valid for this build only and is refused once
		// the upload has arrived.
		Env:          []corev1.EnvVar{{Name: "UPLOAD_TOKEN", Value: token}},
		VolumeMounts: []corev1.VolumeMount{{Name: outVolume, MountPath: "/out", ReadOnly: true}},
		Resources:    uploadResources,
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                new(int64(uploaderUser)),
			RunAsNonRoot:             new(true),
			AllowPrivilegeEscalation: new(false),
			ReadOnlyRootFilesystem:   new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
}

func (r *Runner) volumes(b service.Build) []corev1.Volume {
	volumes := []corev1.Volume{
		{Name: outVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: tmpVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}

	if b.SecureBoot {
		volumes = append(volumes, corev1.Volume{
			Name:         secureBootVol,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: r.cfg.SecureBootSecret}},
		})
	}

	return volumes
}
