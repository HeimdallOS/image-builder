// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package kube runs the imager as a Kubernetes Job.
//
// The Job has two containers. An init container runs the imager and writes
// to an emptyDir volume; the main container runs image-builder upload,
// which sends the output back to the service with a token valid for this
// build only. The Job has no service account token and no credentials.
package kube

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/internal/upload"
)

const (
	pollInterval = 3 * time.Second
	// podCreateGrace is how long a Job may go without a pod before its
	// FailedCreate events count as a failure. The job controller retries
	// for a while, but a quota or an admission policy rarely clears on
	// its own, and a request should not wait for the whole build timeout.
	podCreateGrace = 2 * time.Minute
	cleanupTimeout = 30 * time.Second
	// finishedJobTTL keeps a finished Job long enough to read its logs.
	finishedJobTTL = 10 * time.Minute
)

// Config describes where and how build Jobs run.
type Config struct {
	Client    kubernetes.Interface
	Namespace string
	// CallbackURL is the internal endpoint of the service, such as
	// http://image-builder.ns.svc:8081.
	CallbackURL string
	// UploaderImage is the image-builder image that runs the upload.
	UploaderImage string
	// SecureBootSecret holds the Secure Boot keys; empty disables Secure
	// Boot.
	SecureBootSecret string
	Resources        corev1.ResourceRequirements
	Timeout          time.Duration
}

// Runner runs builds as Jobs and receives their output.
type Runner struct {
	cfg      Config
	receiver *upload.Receiver
}

// New returns a runner that receives uploads through receiver.
func New(cfg Config, receiver *upload.Receiver) *Runner {
	return &Runner{cfg: cfg, receiver: receiver}
}

// Run creates the Job, waits for its upload or its failure, and deletes
// the Job when it succeeded. A failed Job is kept until its time to live
// ends, so that an operator can read its logs.
func (r *Runner) Run(ctx context.Context, b service.Build, outDir string) error {
	token, err := newToken()
	if err != nil {
		return err
	}

	uploaded := r.receiver.Expect(b.ID, token, outDir)
	defer r.receiver.Forget(b.ID)

	job, err := r.cfg.Client.BatchV1().Jobs(r.cfg.Namespace).Create(ctx, r.job(b, token), metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("creating build Job in namespace %s: %w", r.cfg.Namespace, err)
	}

	if err := r.wait(ctx, job.Name, uploaded); err != nil {
		return err
	}

	r.delete(job.Name)

	return nil
}

func (r *Runner) wait(ctx context.Context, jobName string, uploaded <-chan error) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case err := <-uploaded:
			if err != nil {
				return fmt.Errorf("receiving the output of Job %s: %w", jobName, err)
			}

			return nil
		case <-ctx.Done():
			r.delete(jobName)

			return fmt.Errorf("waiting for Job %s: %w", jobName, ctx.Err())
		case <-ticker.C:
			if err := r.checkFailed(ctx, jobName); err != nil {
				return err
			}
		}
	}
}

// checkFailed returns an error with the end of the imager log when the
// Job has failed.
func (r *Runner) checkFailed(ctx context.Context, jobName string) error {
	job, err := r.cfg.Client.BatchV1().Jobs(r.cfg.Namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading Job %s: %w", jobName, err)
	}

	for _, cond := range job.Status.Conditions {
		if cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
			return fmt.Errorf("build Job %s failed: %s\n%s", jobName, cond.Message, r.imagerLog(ctx, jobName))
		}
	}

	return r.checkPodCreated(ctx, job)
}

// checkPodCreated returns an error when the Job has had no pod for
// podCreateGrace and Kubernetes refused to create one, for example because
// the namespace quota is exhausted.
func (r *Runner) checkPodCreated(ctx context.Context, job *batchv1.Job) error {
	if job.Status.Active > 0 || job.Status.Succeeded > 0 || job.Status.Failed > 0 {
		return nil
	}

	if time.Since(job.CreationTimestamp.Time) < podCreateGrace {
		return nil
	}

	events, err := r.cfg.Client.CoreV1().Events(r.cfg.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.kind=Job,involvedObject.name=" + job.Name + ",reason=FailedCreate",
	})
	if err != nil {
		return fmt.Errorf("reading the events of Job %s: %w", job.Name, err)
	}

	if len(events.Items) == 0 {
		return nil
	}

	r.delete(job.Name)

	return fmt.Errorf("build Job %s could not create its pod: %s", job.Name, events.Items[len(events.Items)-1].Message)
}

// imagerLog returns the last lines of the imager log of the Job, or a
// note why it could not be read.
func (r *Runner) imagerLog(ctx context.Context, jobName string) string {
	pods, err := r.cfg.Client.CoreV1().Pods(r.cfg.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return fmt.Sprintf("(no imager log: listing the pods of Job %s: %v)", jobName, err)
	}

	if len(pods.Items) == 0 {
		return fmt.Sprintf("(no imager log: Job %s has no pod)", jobName)
	}

	tail := int64(30)

	data, err := r.cfg.Client.CoreV1().Pods(r.cfg.Namespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{
		Container: imagerContainer,
		TailLines: &tail,
	}).DoRaw(ctx)
	if err != nil {
		return fmt.Sprintf("(no imager log: %v)", err)
	}

	return string(data)
}

// delete removes the Job and its pod in the background. It uses its own
// deadline, because it also runs after the build context has ended.
func (r *Runner) delete(jobName string) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	propagation := metav1.DeletePropagationBackground

	// A Job that is not deleted here is removed by its time to live.
	_ = r.cfg.Client.BatchV1().Jobs(r.cfg.Namespace).Delete(ctx, jobName, metav1.DeleteOptions{PropagationPolicy: &propagation})
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating an upload token: %w", err)
	}

	return hex.EncodeToString(b), nil
}
