// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package kube

import (
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCheckPodCreated(t *testing.T) {
	quotaEvent := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev", Namespace: "ns"},
		InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: "build"},
		Reason:         "FailedCreate",
		Message:        "exceeded quota: tenant-quota",
	}

	tests := []struct {
		name    string
		age     time.Duration
		active  int32
		events  bool
		wantErr string
	}{
		{name: "a new Job gets time to create its pod", age: time.Minute, events: true},
		{name: "a Job with a running pod is fine", age: time.Hour, active: 1, events: true},
		{name: "a Job without pod and without events is still waiting", age: time.Hour},
		{name: "a Job refused its pod fails with the reason", age: time.Hour, events: true, wantErr: "exceeded quota"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name: "build", Namespace: "ns",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-tt.age)),
				},
				Status: batchv1.JobStatus{Active: tt.active},
			}

			client := fake.NewClientset(job)
			if tt.events {
				client = fake.NewClientset(job, quotaEvent)
			}

			r := New(Config{Client: client, Namespace: "ns", Timeout: time.Minute}, nil)

			err := r.checkPodCreated(t.Context(), job)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}
