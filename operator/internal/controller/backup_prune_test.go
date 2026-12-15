package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gameplanev1alpha1 "github.com/GameplanePanel/gameplane/operator/api/v1alpha1"
)

var pruneNow = time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)

func pruneBackup(namespace, name, repo string, phase gameplanev1alpha1.BackupPhase, snapshotID string) *gameplanev1alpha1.Backup {
	return &gameplanev1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: gameplanev1alpha1.BackupSpec{
			Strategy: "restic-snapshot",
			RepoRef:  &gameplanev1alpha1.SecretKeySelector{Name: repo, Key: "repo"},
		},
		Status: gameplanev1alpha1.BackupStatus{Phase: phase, SnapshotID: snapshotID},
	}
}

func pruneRestore(namespace, name, backupName string, phase gameplanev1alpha1.RestorePhase) *gameplanev1alpha1.Restore {
	return &gameplanev1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       gameplanev1alpha1.RestoreSpec{BackupRef: gameplanev1alpha1.LocalObjectRef{Name: backupName}},
		Status:     gameplanev1alpha1.RestoreStatus{Phase: phase},
	}
}

func listPruneJobs(t *testing.T, r *BackupReconciler) []batchv1.Job {
	t.Helper()
	var jobs batchv1.JobList
	if err := r.List(context.Background(), &jobs); err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	return jobs.Items
}

func runPrune(t *testing.T, r *BackupReconciler, now time.Time) {
	t.Helper()
	if err := r.pruneRepositories(context.Background(), now); err != nil {
		t.Fatalf("pruneRepositories: %v", err)
	}
}

func TestPruneRepositoriesCreatesOneJobPerRepository(t *testing.T) {
	r, _ := newForgetReconciler(t,
		pruneBackup("ns", "a1", "repo-a", gameplanev1alpha1.BackupPhaseSucceeded, "deadbeef"),
		pruneBackup("ns", "a2", "repo-a", gameplanev1alpha1.BackupPhaseSucceeded, "cafebabe"),
		pruneBackup("ns", "b1", "repo-b", gameplanev1alpha1.BackupPhaseSucceeded, "f00dcafe"),
		pruneBackup("other", "c1", "repo-a", gameplanev1alpha1.BackupPhaseSucceeded, "0badf00d"),
	)

	runPrune(t, r, pruneNow)

	if jobs := listPruneJobs(t, r); len(jobs) != 3 {
		t.Fatalf("jobs = %d, want 3 (one per namespace/secret)", len(jobs))
	}
}

func TestPruneRepositoriesIsIdempotentPerDay(t *testing.T) {
	r, _ := newForgetReconciler(t,
		pruneBackup("ns", "a1", "repo-a", gameplanev1alpha1.BackupPhaseSucceeded, "deadbeef"),
	)

	runPrune(t, r, pruneNow)
	runPrune(t, r, pruneNow.Add(time.Hour))
	if jobs := listPruneJobs(t, r); len(jobs) != 1 {
		t.Fatalf("same day jobs = %d, want 1", len(jobs))
	}

	runPrune(t, r, pruneNow.AddDate(0, 0, 1))
	if jobs := listPruneJobs(t, r); len(jobs) != 2 {
		t.Fatalf("next day jobs = %d, want 2", len(jobs))
	}
}

func TestPruneRepositoriesSkipsBusyAndUnusableRepositories(t *testing.T) {
	done := gameplanev1alpha1.BackupPhaseSucceeded
	volume := pruneBackup("ns", "vol", "repo-volume", done, "deadbeef")
	volume.Spec.Strategy = "volume-snapshot"
	r, _ := newForgetReconciler(t,
		pruneBackup("ns", "run-ok", "repo-running", done, "deadbeef"),
		pruneBackup("ns", "run-now", "repo-running", gameplanev1alpha1.BackupPhaseRunning, ""),
		pruneBackup("ns", "pend-ok", "repo-pending", done, "deadbeef"),
		pruneBackup("ns", "pend-now", "repo-pending", gameplanev1alpha1.BackupPhasePending, ""),
		pruneBackup("ns", "restore-src", "repo-restore", done, "deadbeef"),
		pruneRestore("ns", "restore-active", "restore-src", gameplanev1alpha1.RestorePhaseRunning),
		volume,
		pruneBackup("ns", "empty", "repo-empty", done, ""),
		pruneBackup("ns", "free", "repo-free", done, "deadbeef"),
		pruneRestore("ns", "restore-done", "free", gameplanev1alpha1.RestorePhaseSucceeded),
	)

	runPrune(t, r, pruneNow)

	jobs := listPruneJobs(t, r)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1 (only repo-free)", len(jobs))
	}
	if want := pruneJobName(resticRepo{namespace: "ns", secret: "repo-free"}, "2026-12-15"); jobs[0].Name != want {
		t.Fatalf("job name = %q, want %q", jobs[0].Name, want)
	}
}

func TestPruneJobSpecRunsPruneOnly(t *testing.T) {
	r, _ := newForgetReconciler(t,
		pruneBackup("ns", "a1", "repo-a", gameplanev1alpha1.BackupPhaseSucceeded, "deadbeef"),
	)
	runPrune(t, r, pruneNow)

	jobs := listPruneJobs(t, r)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	job := jobs[0]
	if *job.Spec.BackoffLimit != 1 {
		t.Fatalf("backoffLimit = %d, want 1", *job.Spec.BackoffLimit)
	}
	if *job.Spec.ActiveDeadlineSeconds != 7200 {
		t.Fatalf("activeDeadlineSeconds = %d, want 7200", *job.Spec.ActiveDeadlineSeconds)
	}
	if *job.Spec.TTLSecondsAfterFinished != 172800 {
		t.Fatalf("ttlSecondsAfterFinished = %d, want 172800", *job.Spec.TTLSecondsAfterFinished)
	}
	if got := job.Spec.Template.Labels[backupRestoreJobLabel]; got != backupRestoreJobValue {
		t.Fatalf("pod label %s = %q, want %q", backupRestoreJobLabel, got, backupRestoreJobValue)
	}

	pod := job.Spec.Template.Spec
	if pod.RestartPolicy != "Never" {
		t.Fatalf("restartPolicy = %q, want Never", pod.RestartPolicy)
	}
	if pod.SecurityContext == nil || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatalf("pod security context does not run as non-root: %+v", pod.SecurityContext)
	}

	container := pod.Containers[0]
	if len(container.Args) != 1 || container.Args[0] != pruneScript {
		t.Fatalf("args = %q, want the prune script", container.Args)
	}
	if !strings.Contains(pruneScript, "restic prune") || strings.Contains(pruneScript, "forget") {
		t.Fatalf("prune script must run prune and never forget: %q", pruneScript)
	}
	if !reflect.DeepEqual(container.Env, resticEnv("repo-a")) {
		t.Fatalf("env = %+v, want resticEnv(repo-a)", container.Env)
	}
	if !reflect.DeepEqual(container.SecurityContext, resticContainerSecurityContext()) {
		t.Fatalf("container security context = %+v, want the restic one", container.SecurityContext)
	}
	if got := container.Resources.Limits.Memory(); got.Cmp(resource.MustParse(DefaultForgetJobMemoryLimit)) != 0 {
		t.Fatalf("memory limit = %s, want %s", got.String(), DefaultForgetJobMemoryLimit)
	}
}

func TestRunDailyPruneStopsOnCancel(t *testing.T) {
	r, _ := newForgetReconciler(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := r.runDailyPrune(ctx); err != nil {
		t.Fatalf("runDailyPrune returned %v after cancel, want nil", err)
	}
}

func TestNextPruneTimeIsNextSixUTC(t *testing.T) {
	cases := map[string]struct {
		now  time.Time
		want time.Time
	}{
		"before six": {
			now:  time.Date(2026, 12, 15, 5, 59, 0, 0, time.UTC),
			want: time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC),
		},
		"exactly six": {
			now:  time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC),
			want: time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC),
		},
		"after six": {
			now:  time.Date(2026, 12, 15, 23, 0, 0, 0, time.UTC),
			want: time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC),
		},
	}
	for name, tc := range cases {
		if got := nextPruneTime(tc.now); !got.Equal(tc.want) {
			t.Fatalf("%s: nextPruneTime = %s, want %s", name, got, tc.want)
		}
	}
}
