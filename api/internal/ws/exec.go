package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/GameplanePanel/gameplane/api/internal/audit"
	"github.com/GameplanePanel/gameplane/api/internal/httperr"
	"github.com/GameplanePanel/gameplane/api/internal/kube"
	"github.com/GameplanePanel/gameplane/api/internal/messages"
	"github.com/GameplanePanel/gameplane/api/internal/rbac"
	"github.com/GameplanePanel/gameplane/api/internal/scope"
)

const (
	shellDefaultTimeout = 30 * time.Second
	shellAuditTarget    = 200
	shellScript         = `cd "$0" || exit; umask 002; sh -c "$1"; status=$?; find . -type d ! -perm -g+w -exec chmod g+w {} + 2>/dev/null; exit $status`
)

type shellRequest struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

type shellResponse struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
}

func mountShell(r chi.Router, reg *kube.Registry, auditor *audit.Auditor) {
	r.Post("/servers/{name}/shell", func(w http.ResponseWriter, req *http.Request) {
		k, ok := streamClient(w, req, reg)
		if !ok {
			return
		}
		if k.Config == nil {
			http.Error(w, "cluster unavailable", http.StatusServiceUnavailable)
			return
		}
		runShell(w, req, k, auditor, serverShellTarget)
	})
	r.Post("/repositories/{name}/shell", func(w http.ResponseWriter, req *http.Request) {
		if c := strings.TrimSpace(req.URL.Query().Get("cluster")); c != "" && c != scope.DefaultCluster {
			httperr.WriteMessage(w, req, messages.New(httperr.IDForbidden, nil))
			return
		}
		grant, ok := rbac.RepositoryGrantFrom(req.Context())
		var k *kube.Client
		if reg != nil {
			k = reg.Default()
		}
		if !ok || grant.Identity.Cluster != scope.DefaultCluster || k == nil || k.Config == nil || k.Typed == nil {
			httperr.WriteMessage(w, req, messages.New(httperr.IDNotFound, nil))
			return
		}
		runShell(w, req, k, auditor, repositoryShellTarget)
	})
}

type shellTarget func(ctx context.Context, k *kube.Client, ns, name string) (*corev1.Pod, string, string, error)

func serverShellTarget(ctx context.Context, k *kube.Client, ns, name string) (*corev1.Pod, string, string, error) {
	pod, err := serverPod(ctx, k, ns, name)
	if err != nil {
		return nil, "", "", err
	}
	return pod, "game", dataMountPath(pod), nil
}

func repositoryShellTarget(ctx context.Context, k *kube.Client, ns, name string) (*corev1.Pod, string, string, error) {
	pod, err := k.Typed.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{})
	if err != nil {
		return nil, "", "", fmt.Errorf("get repository pod %s/%s-0: %w", ns, name, err)
	}
	if pod.Labels["app.kubernetes.io/name"] != "gameplane-repo" || pod.Labels["app.kubernetes.io/instance"] != name {
		return nil, "", "", apierrors.NewNotFound(corev1.Resource("pods"), pod.Name)
	}
	return pod, "agent", "/repo", nil
}

func runShell(w http.ResponseWriter, req *http.Request, k *kube.Client, auditor *audit.Auditor, target shellTarget) {
	name := chi.URLParam(req, "name")
	ns, err := scope.Resolve(req)
	if err != nil {
		httperr.Write(w, req, err)
		return
	}
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		httperr.WriteMessage(w, req, messages.New("server.ws.invalid_server_name", nil))
		return
	}
	pod, container, dir, err := target(req.Context(), k, ns, name)
	if err != nil {
		httperr.Write(w, req, err)
		return
	}
	body, err := decodeShell(req.Body)
	if err != nil {
		httperr.Write(w, req, apierrors.NewBadRequest(err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), shellTimeout(body.TimeoutSeconds))
	defer cancel()
	out, err := execShell(ctx, k, pod, container, dir, body.Command)
	status := http.StatusOK
	if err != nil {
		status = http.StatusInternalServerError
	}
	if auditor != nil && auditor.WriteSync(req.Context(), http.MethodPost, req.URL.Path, clipRunes(body.Command, shellAuditTarget), "", status) == nil {
		audit.MarkRecorded(req.Context())
	}
	if err != nil {
		httperr.Write(w, req, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func decodeShell(r io.Reader) (shellRequest, error) {
	var body shellRequest
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return body, fmt.Errorf("invalid shell request: %w", err)
	}
	if strings.TrimSpace(body.Command) == "" {
		return body, errors.New("command must be non-empty")
	}
	return body, nil
}

func shellTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return shellDefaultTimeout
	}
	return time.Duration(seconds) * time.Second
}

func dataMountPath(pod *corev1.Pod) string {
	for _, container := range pod.Spec.Containers {
		if container.Name != "game" {
			continue
		}
		for _, mount := range container.VolumeMounts {
			if mount.Name == "data" {
				return mount.MountPath
			}
		}
	}
	return "/data"
}

func execShell(ctx context.Context, k *kube.Client, pod *corev1.Pod, container, dir, command string) (shellResponse, error) {
	target := k.Typed.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod.Name).
		Namespace(pod.Namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   []string{"sh", "-c", shellScript, dir, command},
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec).
		URL()
	executor, err := k.NewSPDYExecutor(http.MethodPost, target)
	if err != nil {
		return shellResponse{}, fmt.Errorf("build shell executor for pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: stdout, Stderr: stderr})
	out := shellResponse{Stdout: stdout.String(), Stderr: stderr.String()}
	return shellResult(ctx, out, err, pod)
}

func shellResult(ctx context.Context, out shellResponse, err error, pod *corev1.Pod) (shellResponse, error) {
	var exitErr utilexec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		out.ExitCode = exitErr.ExitStatus()
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		out.ExitCode = 124
		out.Stderr += "\ncommand timed out"
	default:
		return out, fmt.Errorf("run shell in pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	return out, nil
}

func clipRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
