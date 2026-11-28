package ws

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GameplanePanel/gameplane/api/internal/kube"
)

func TestRepositoryShellTarget(t *testing.T) {
	pod := func(name, app, instance string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "games", Labels: map[string]string{"app.kubernetes.io/name": app, "app.kubernetes.io/instance": instance}}}
	}
	k := &kube.Client{Typed: fake.NewClientset(pod("lit-0", "gameplane-repo", "lit"), pod("lobby-0", "gameplane", "lobby"))}
	got, container, dir, err := repositoryShellTarget(context.Background(), k, "games", "lit")
	if err != nil || got.Name != "lit-0" || container != "agent" || dir != "/repo" {
		t.Fatalf("repositoryShellTarget(lit) = %v %q %q %v", got, container, dir, err)
	}
	for _, name := range []string{"lobby", "missing"} {
		if _, _, _, err := repositoryShellTarget(context.Background(), k, "games", name); err == nil {
			t.Fatalf("repositoryShellTarget(%s) accepted a non-repository pod", name)
		}
	}
}
