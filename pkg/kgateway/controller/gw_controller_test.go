package controller

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"istio.io/istio/pkg/kube/controllers"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/bootstrapoverlay"
)

func TestTruncateText(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		limit int
		want  string
	}{
		{
			name:  "a text within the limit is returned as it is",
			text:  "short",
			limit: 100,
			want:  "short",
		},
		{
			name:  "a text at the limit is returned as it is",
			text:  strings.Repeat("a", 100),
			limit: 100,
			want:  strings.Repeat("a", 100),
		},
		{
			name:  "a longer text keeps its start and says it was cut",
			text:  strings.Repeat("a", 101),
			limit: 100,
			want:  strings.Repeat("a", 100-len(truncatedSuffix)) + truncatedSuffix,
		},
		{
			// The cut would fall inside the last two-byte character, so the whole
			// character is left out.
			name:  "a character is not split",
			text:  strings.Repeat("a", 99-len(truncatedSuffix)) + "éé" + strings.Repeat("a", 100),
			limit: 100,
			want:  strings.Repeat("a", 99-len(truncatedSuffix)) + truncatedSuffix,
		},
		{
			name:  "a limit shorter than the suffix keeps the start without the suffix",
			text:  strings.Repeat("a", 100),
			limit: 10,
			want:  strings.Repeat("a", 10),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := truncateText(tt.text, tt.limit)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, len(got), tt.limit, "the text should be at most the limit")
			assert.True(t, utf8.ValidString(got), "the cut text should be valid UTF-8")
		})
	}
}

func TestReplicaSetRevisionChanged(t *testing.T) {
	// rs returns a ReplicaSet with the given replicas, checksum annotation and ready
	// replicas.
	rs := func(replicas int32, sum string, ready int32) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{
			Spec: appsv1.ReplicaSetSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{bootstrapoverlay.ChecksumAnnotation: sum},
				}},
			},
			Status: appsv1.ReplicaSetStatus{ReadyReplicas: ready},
		}
	}

	tests := []struct {
		name string
		e    controllers.Event
		want bool
	}{
		{
			name: "a status update is ignored",
			e:    controllers.Event{Event: controllers.EventUpdate, Old: rs(3, "a", 1), New: rs(3, "a", 2)},
			want: false,
		},
		{
			name: "a scale between nonzero counts is ignored",
			e:    controllers.Event{Event: controllers.EventUpdate, Old: rs(3, "a", 3), New: rs(2, "a", 3)},
			want: false,
		},
		{
			name: "a scale to zero frees the revision",
			e:    controllers.Event{Event: controllers.EventUpdate, Old: rs(1, "a", 1), New: rs(0, "a", 1)},
			want: true,
		},
		{
			name: "a scale up from zero uses the revision",
			e:    controllers.Event{Event: controllers.EventUpdate, Old: rs(0, "a", 0), New: rs(1, "a", 0)},
			want: true,
		},
		{
			name: "a change to the checksum annotation",
			e:    controllers.Event{Event: controllers.EventUpdate, Old: rs(1, "a", 1), New: rs(1, "b", 1)},
			want: true,
		},
		{
			name: "an add with replicas",
			e:    controllers.Event{Event: controllers.EventAdd, New: rs(1, "a", 0)},
			want: true,
		},
		{
			name: "an add with no replicas is ignored",
			e:    controllers.Event{Event: controllers.EventAdd, New: rs(0, "a", 0)},
			want: false,
		},
		{
			name: "a delete with replicas frees the revision",
			e:    controllers.Event{Event: controllers.EventDelete, Old: rs(1, "a", 1)},
			want: true,
		},
		{
			name: "a delete with no replicas is ignored",
			e:    controllers.Event{Event: controllers.EventDelete, Old: rs(0, "a", 0)},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, replicaSetRevisionChanged(tt.e))
		})
	}
}
