package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	ctrl "sigs.k8s.io/controller-runtime"

	gameplanev1alpha1 "github.com/GameplanePanel/gameplane/operator/api/v1alpha1"
)

const (
	pruneHourUTC                  = 6
	pruneJobBackoffLimit    int32 = 1
	pruneJobDeadlineSeconds int64 = 2 * 60 * 60
	pruneJobTTLSeconds      int32 = 2 * 24 * 60 * 60
	pruneScript                   = "restic unlock || true\nexec restic prune --max-repack-size 512G --retry-lock 10m " + resticStuckRequestTimeout
)

type resticRepo struct {
	namespace string
	secret    string
}

func (r *BackupReconciler) runDailyPrune(ctx context.Context) error {
	logger := ctrl.LoggerFrom(ctx)
	for {
		timer := time.NewTimer(time.Until(nextPruneTime(time.Now())))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case now := <-timer.C:
			if err := r.pruneRepositories(ctx, now); err != nil {
				logger.Error(err, "daily restic prune")
			}
		}
	}
}

func nextPruneTime(now time.Time) time.Time {
	now = now.UTC()
	next := time.Date(now.Year(), now.Month(), now.Day(), pruneHourUTC, 0, 0, 0, time.UTC)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func (r *BackupReconciler) pruneRepositories(ctx context.Context, now time.Time) error {
	var backups gameplanev1alpha1.BackupList
	if err := r.List(ctx, &backups); err != nil {
		return fmt.Errorf("list backups for prune: %w", err)
	}
	var restores gameplanev1alpha1.RestoreList
	if err := r.List(ctx, &restores); err != nil {
		return fmt.Errorf("list restores for prune: %w", err)
	}

	busy := map[resticRepo]bool{}
	candidates := map[resticRepo]bool{}
	for i := range backups.Items {
		backup := &backups.Items[i]
		if backup.Spec.Strategy == "volume-snapshot" || backup.Spec.RepoRef == nil {
			continue
		}
		repo := resticRepo{namespace: backup.Namespace, secret: backup.Spec.RepoRef.Name}
		if !backup.DeletionTimestamp.IsZero() || snapshotPinned(backup, &restores) {
			busy[repo] = true
			continue
		}
		switch backup.Status.Phase {
		case gameplanev1alpha1.BackupPhaseSucceeded:
			if backup.Status.SnapshotID != "" {
				candidates[repo] = true
			}
		case gameplanev1alpha1.BackupPhaseFailed:
			continue
		default:
			busy[repo] = true
		}
	}

	day := now.UTC().Format("2006-01-02")
	var errs []error
	for repo := range candidates {
		if busy[repo] {
			continue
		}
		if err := r.createPruneJob(ctx, repo, day); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *BackupReconciler) createPruneJob(ctx context.Context, repo resticRepo, day string) error {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: pruneJobName(repo, day), Namespace: repo.namespace},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To(pruneJobBackoffLimit),
			ActiveDeadlineSeconds:   ptr.To(pruneJobDeadlineSeconds),
			TTLSecondsAfterFinished: ptr.To(pruneJobTTLSeconds),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{backupRestoreJobLabel: backupRestoreJobValue}},
				Spec:       r.maintenancePod(repo.secret, pruneScript),
			},
		},
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create prune job for %s/%s: %w", repo.namespace, repo.secret, err)
	}
	return nil
}

func pruneJobName(repo resticRepo, day string) string {
	sum := sha256.Sum256([]byte(repo.namespace + "/" + repo.secret + "/" + day))
	return fmt.Sprintf("restic-prune-%x", sum[:8])
}
