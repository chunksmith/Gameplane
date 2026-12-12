package handlers

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GameplanePanel/gameplane/api/internal/kube"
	"github.com/GameplanePanel/gameplane/api/internal/scope"
	"github.com/GameplanePanel/gameplane/api/internal/ws"
)

const (
	repositoryFetchInterval = 5 * time.Minute
	repositoryFetchTimeout  = 2 * time.Minute
)

type repositoryFetch func(ctx context.Context, ns, name, uid, token string) error

// RunRepositoryAutoFetch fetches every ready repository with its owner's GitHub token until ctx ends.
func RunRepositoryAutoFetch(ctx context.Context, reg *kube.Registry, agent *ws.RepoAgent, tokens GitHubTokens) {
	ticker := time.NewTicker(repositoryFetchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, ns := range slices.Compact(slices.Sorted(slices.Values(scope.AllowedNamespaces))) {
				list, err := reg.Default().Dynamic.Resource(kube.GVRRepository).Namespace(ns).List(ctx, metav1.ListOptions{})
				if err != nil {
					slog.Debug("repository auto-fetch list", "namespace", ns, "err", err)
					continue
				}
				fetchRepositories(ctx, list.Items, tokens.Credentials, agent.Fetch)
			}
		}
	}
}

func fetchRepositories(ctx context.Context, repos []unstructured.Unstructured, creds ws.GitCredentialSource, fetch repositoryFetch) {
	for i := range repos {
		repo := &repos[i]
		owner, err := strconv.ParseInt(repo.GetAnnotations()[ownerIDAnnotation], 10, 64)
		if err != nil || !repositoryAgentReady(repo) {
			continue
		}
		owned, ok := creds(ctx, owner)
		if !ok {
			continue
		}
		fetchCtx, cancel := context.WithTimeout(ctx, repositoryFetchTimeout)
		err = fetch(fetchCtx, repo.GetNamespace(), repo.GetName(), string(repo.GetUID()), owned.Token)
		cancel()
		if err != nil {
			slog.Debug("repository auto-fetch", "namespace", repo.GetNamespace(), "name", repo.GetName(), "err", err)
		}
	}
}
