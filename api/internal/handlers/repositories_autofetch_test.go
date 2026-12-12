package handlers

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GameplanePanel/gameplane/api/internal/ws"
)

func TestFetchRepositoriesUsesOwnerToken(t *testing.T) {
	repo := func(name, owner string, ready bool) unstructured.Unstructured {
		status := "False"
		if ready {
			status = "True"
		}
		obj := unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "games", "uid": "uid-" + name},
			"status":   map[string]any{"conditions": []any{map[string]any{"type": "AgentReady", "status": status}}},
		}}
		obj.SetAnnotations(map[string]string{ownerIDAnnotation: owner})
		return obj
	}
	creds := func(_ context.Context, user int64) (ws.GitCredentials, bool) {
		return ws.GitCredentials{Token: "ghp_owner"}, user == 1
	}
	var fetched []string
	fetch := func(_ context.Context, ns, name, uid, token string) error {
		fetched = append(fetched, ns+"/"+name+"/"+uid+"/"+token)
		return nil
	}
	fetchRepositories(context.Background(), []unstructured.Unstructured{
		repo("site", "1", true), repo("tokenless", "2", true), repo("starting", "1", false), repo("orphan", "", true),
	}, creds, fetch)
	if len(fetched) != 1 || fetched[0] != "games/site/uid-site/ghp_owner" {
		t.Fatalf("fetched = %v, want only games/site with the owner's token", fetched)
	}
}
