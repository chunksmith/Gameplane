package controller

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	gameplanev1alpha1 "github.com/GameplanePanel/gameplane/operator/api/v1alpha1"
)

const annoSnapshotForgetStartedAt = "backup.gameplane.local/forget-started-at"

// conditionSnapshotForgotten is the Backup condition finalizeSnapshot writes
// when it finishes: True once the snapshot is forgotten, False when the
// operator gave up and left it in the repository.
const conditionSnapshotForgotten = "SnapshotForgotten"

const maxSnapshotForgetWait = 24 * time.Hour

const (
	// forgetJobBackoffLimit and forgetJobDeadlineSeconds bound one forget Job:
	// three pod retries, two hours in total.
	forgetJobBackoffLimit    int32 = 3
	forgetJobDeadlineSeconds int64 = 7200

	DefaultForgetJobMemoryLimit = "8Gi"

	forgetJobSuffix = "-forget"
	// maxForgetJobNameLen keeps the Job name (and the job-name pod label derived
	// from it) well inside the 63-character label limit.
	maxForgetJobNameLen = 56
	forgetJobLabel      = "gameplane.local/forget-job"
	// forgetSnapshotIDEnv carries the snapshot id into the forget container, so
	// the id is never interpolated into the shell script.
	forgetSnapshotIDEnv = "FORGET_SNAPSHOT_ID"

	// Requeue intervals for the three things finalizeSnapshot can wait on.
	forgetBackupJobPollInterval = 5 * time.Second
	forgetJobPollInterval       = 5 * time.Second
	forgetRestorePollInterval   = 15 * time.Second
)

// snapshotIDPattern matches a restic snapshot id as printed by `restic backup
// --json` (the 8-character short id) or in full (64 hex characters). The id
// reaches the forget Job through status.snapshotID, which the operator wrote
// from restic's own output; this is the defense against ever handing anything
// else to a command that deletes repository data.
var snapshotIDPattern = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// wantsSnapshotFinalizer reports whether b owns (or may come to own) a snapshot
// in a restic repository and so needs BackupSnapshotFinalizer. Volume-snapshot
// Backups are excluded: their VolumeSnapshot is garbage-collected through its
// owner reference. A Failed Backup is excluded because it never produced a
// snapshot id to forget.
func wantsSnapshotFinalizer(b *gameplanev1alpha1.Backup) bool {
	return b.Spec.Strategy != "volume-snapshot" &&
		b.Spec.RepoRef != nil &&
		b.Status.Phase != gameplanev1alpha1.BackupPhaseFailed
}

// finalizeDelete runs on a Backup marked for deletion, in two stages. Stage 1
// (finalizeUnquiesce) releases a quiesced game world; stage 2 (finalizeSnapshot)
// forgets the restic snapshot. Unquiesce goes first because it is time
// critical: a world left with auto-save off is worse than an orphaned snapshot.
func (r *BackupReconciler) finalizeDelete(ctx context.Context, b *gameplanev1alpha1.Backup) (ctrl.Result, error) {
	if controllerutil.ContainsFinalizer(b, gameplanev1alpha1.BackupFinalizer) {
		res, err := r.finalizeUnquiesce(ctx, b)
		if err != nil || res.RequeueAfter > 0 {
			return res, err
		}
	}
	if !controllerutil.ContainsFinalizer(b, gameplanev1alpha1.BackupSnapshotFinalizer) {
		return ctrl.Result{}, nil
	}
	return r.finalizeSnapshot(ctx, b)
}

func (r *BackupReconciler) finalizeSnapshot(ctx context.Context, b *gameplanev1alpha1.Backup) (ctrl.Result, error) {
	// Nothing was ever written to a restic repository.
	if b.Spec.Strategy == "volume-snapshot" || b.Spec.RepoRef == nil {
		return r.releaseSnapshotFinalizer(ctx, b)
	}

	expired, err := r.snapshotForgetExpired(ctx, b)
	if err != nil {
		return ctrl.Result{}, err
	}
	if expired {
		return r.abandonSnapshotForget(ctx, b, fmt.Sprintf("gave up after %s", maxSnapshotForgetWait))
	}

	// A snapshot must not appear after the forget ran, so make sure the
	// Backup's own restic Job is gone first.
	waiting, err := r.clearBackupJob(ctx, b)
	if err != nil {
		return ctrl.Result{}, err
	}
	if waiting {
		return ctrl.Result{RequeueAfter: forgetBackupJobPollInterval}, nil
	}

	id := b.Status.SnapshotID
	switch {
	case id == "":
		if mayHaveWrittenSnapshot(b) {
			r.recordEvent(b, corev1.EventTypeWarning, "SnapshotForgetSkipped",
				"no snapshot id was recorded for this Backup, so any snapshot it wrote "+
					"to the repository is left in place")
		}
		return r.releaseSnapshotFinalizer(ctx, b)
	case !snapshotIDPattern.MatchString(id):
		r.recordEvent(b, corev1.EventTypeWarning, "SnapshotForgetSkipped",
			fmt.Sprintf("status.snapshotID %q is not a restic snapshot id; leaving it in the repository", id))
		return r.releaseSnapshotFinalizer(ctx, b)
	}

	pinned, err := r.pinnedByRestore(ctx, b)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pinned {
		return ctrl.Result{RequeueAfter: forgetRestorePollInterval}, nil
	}

	secretName := b.Spec.RepoRef.Name
	var repoSecret corev1.Secret
	if err := r.backupAPIReader().Get(ctx, types.NamespacedName{Namespace: b.Namespace, Name: secretName}, &repoSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return r.abandonSnapshotForget(ctx, b, fmt.Sprintf("repo Secret %q not found", secretName))
		}
		return ctrl.Result{}, fmt.Errorf("get repo secret %s for snapshot forget: %w", secretName, err)
	}
	if missing := missingRepoSecretKeys(&repoSecret); len(missing) > 0 {
		return r.abandonSnapshotForget(ctx, b, fmt.Sprintf("repo Secret %q is missing required key(s): %s",
			secretName, strings.Join(missing, ", ")))
	}

	return r.runForgetJob(ctx, b, &repoSecret)
}

func (r *BackupReconciler) runForgetJob(ctx context.Context, b *gameplanev1alpha1.Backup, secret *corev1.Secret) (ctrl.Result, error) {
	poll := ctrl.Result{RequeueAfter: forgetJobPollInterval}
	key := types.NamespacedName{Namespace: b.Namespace, Name: forgetJobName("gp-" + secret.Name)}
	var job batchv1.Job
	err := r.backupAPIReader().Get(ctx, key, &job)
	if apierrors.IsNotFound(err) {
		ids, err := r.forgetBatch(ctx, b)
		if err != nil {
			return ctrl.Result{}, err
		}
		if len(ids) == 0 {
			return poll, nil
		}
		job.Name, job.Namespace = key.Name, key.Namespace
		job.Labels = map[string]string{forgetJobLabel: job.Name}
		job.Spec.BackoffLimit = ptr.To(forgetJobBackoffLimit)
		job.Spec.ActiveDeadlineSeconds = ptr.To(forgetJobDeadlineSeconds)
		job.Spec.TTLSecondsAfterFinished = ptr.To(finishedJobTTLSeconds)
		job.Spec.Template.Labels = map[string]string{
			backupRestoreJobLabel: backupRestoreJobValue,
			forgetJobLabel:        job.Name,
		}
		job.Spec.Template.Spec = r.maintenancePod(secret.Name, forgetScript)
		env := &job.Spec.Template.Spec.Containers[0].Env
		*env = append(*env, corev1.EnvVar{Name: forgetSnapshotIDEnv, Value: strings.Join(ids, " ")})
		if err := controllerutil.SetControllerReference(secret, &job, r.Scheme, controllerutil.WithBlockOwnerDeletion(false)); err != nil {
			return ctrl.Result{}, fmt.Errorf("set forget job owner: %w", err)
		}
		if err := r.Create(ctx, &job); err != nil && !apierrors.IsAlreadyExists(err) {
			if apierrors.HasStatusCause(err, corev1.NamespaceTerminatingCause) {
				return r.abandonSnapshotForget(ctx, b, "namespace is terminating")
			}
			return ctrl.Result{}, fmt.Errorf("create snapshot forget job: %w", err)
		}
		return poll, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get snapshot forget job: %w", err)
	}
	if !metav1.IsControlledBy(&job, secret) || job.Labels[forgetJobLabel] != key.Name {
		return ctrl.Result{}, fmt.Errorf("unrelated job occupies %s", key)
	}
	if !job.DeletionTimestamp.IsZero() {
		return poll, nil
	}
	switch {
	case job.Status.Succeeded > 0:
		ids := forgetJobIDs(&job)
		if slices.Contains(ids, b.Status.SnapshotID) {
			return r.snapshotForgotten(ctx, b)
		}
		var backups gameplanev1alpha1.BackupList
		if err := r.backupAPIReader().List(ctx, &backups, client.InNamespace(b.Namespace)); err != nil {
			return ctrl.Result{}, fmt.Errorf("list outstanding forgets: %w", err)
		}
		for i := range backups.Items {
			other := &backups.Items[i]
			if pendingForget(other, secret.Name) && slices.Contains(ids, other.Status.SnapshotID) {
				return poll, nil
			}
		}
	case jobPermanentlyFailed(&job):
		for _, condition := range job.Status.Conditions {
			if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
				if delay := time.Until(condition.LastTransitionTime.Add(5 * time.Minute)); delay > 0 {
					return ctrl.Result{RequeueAfter: delay}, nil
				}
			}
		}
		r.recordEvent(b, corev1.EventTypeWarning, "SnapshotForgetRetry", jobFailureMessage(&job))
	default:
		return poll, nil
	}
	if err := r.Delete(ctx, &job, client.Preconditions{UID: &job.UID}, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("remove finished forget job: %w", err)
	}
	return poll, nil
}

func forgetJobIDs(job *batchv1.Job) []string {
	for _, container := range job.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == forgetSnapshotIDEnv {
				return strings.Fields(env.Value)
			}
		}
	}
	return nil
}

func pendingForget(b *gameplanev1alpha1.Backup, secret string) bool {
	return !b.DeletionTimestamp.IsZero() && b.Spec.RepoRef != nil && b.Spec.RepoRef.Name == secret &&
		b.Spec.Strategy != "volume-snapshot" && controllerutil.ContainsFinalizer(b, gameplanev1alpha1.BackupSnapshotFinalizer)
}

func (r *BackupReconciler) forgetBatch(ctx context.Context, b *gameplanev1alpha1.Backup) ([]string, error) {
	var backups gameplanev1alpha1.BackupList
	reader := r.backupAPIReader()
	if err := reader.List(ctx, &backups, client.InNamespace(b.Namespace)); err != nil {
		return nil, fmt.Errorf("list snapshot forget candidates: %w", err)
	}
	var restores gameplanev1alpha1.RestoreList
	if err := reader.List(ctx, &restores, client.InNamespace(b.Namespace)); err != nil {
		return nil, fmt.Errorf("list snapshot pins: %w", err)
	}
	var ids []string
	for i := range backups.Items {
		other := &backups.Items[i]
		if !pendingForget(other, b.Spec.RepoRef.Name) || !snapshotIDPattern.MatchString(other.Status.SnapshotID) {
			continue
		}
		if controllerutil.ContainsFinalizer(other, gameplanev1alpha1.BackupFinalizer) {
			if time.Since(other.DeletionTimestamp.Time) < forgetJobPollInterval {
				return nil, nil
			}
			continue
		}
		if other.Status.Phase != gameplanev1alpha1.BackupPhaseSucceeded && (other.UID != b.UID || other.Name != b.Name) {
			continue
		}
		if !snapshotPinned(other, &restores) {
			ids = append(ids, other.Status.SnapshotID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids[:min(len(ids), 512)], nil
}

// snapshotForgetExpired records (on first call) when finalizeSnapshot started
// on b and reports whether maxSnapshotForgetWait has elapsed since. The
// timestamp lives in an annotation so it survives reconciles and operator
// restarts; a malformed value counts as expired so it cannot wedge deletion.
func (r *BackupReconciler) snapshotForgetExpired(ctx context.Context, b *gameplanev1alpha1.Backup) (bool, error) {
	since, ok := b.Annotations[annoSnapshotForgetStartedAt]
	if !ok {
		patchBackupAnnotations(b, map[string]string{
			annoSnapshotForgetStartedAt: time.Now().UTC().Format(time.RFC3339),
		})
		if err := r.Update(ctx, b); err != nil {
			return false, fmt.Errorf("record snapshot forget start: %w", err)
		}
		return false, nil
	}
	startedAt, parseErr := time.Parse(time.RFC3339, since)
	if parseErr == nil {
		return time.Since(startedAt) >= maxSnapshotForgetWait, nil
	}
	return true, nil
}

// clearBackupJob makes sure the Backup's own restic Job can no longer write to
// the repository. A terminal Backup's Job is finished already. For a Backup
// deleted mid-run (a user delete, or a BackupSchedule with concurrencyPolicy
// Replace) the Job is deleted with foreground propagation, which keeps the Job
// object until its pods are gone, and waiting reports true until then.
func (r *BackupReconciler) clearBackupJob(ctx context.Context, b *gameplanev1alpha1.Backup) (bool, error) {
	if b.Status.Phase == gameplanev1alpha1.BackupPhaseSucceeded ||
		b.Status.Phase == gameplanev1alpha1.BackupPhaseFailed {
		return false, nil
	}
	var job batchv1.Job
	if err := r.Get(ctx, types.NamespacedName{Namespace: b.Namespace, Name: b.Name}, &job); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get backup job %s: %w", b.Name, err)
	}
	if !job.DeletionTimestamp.IsZero() {
		return true, nil
	}
	if job.Status.Succeeded > 0 || jobPermanentlyFailed(&job) {
		return false, nil
	}
	if err := r.Delete(ctx, &job, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil &&
		!apierrors.IsNotFound(err) {
		return false, fmt.Errorf("delete in-flight backup job %s: %w", b.Name, err)
	}
	return true, nil
}

// mayHaveWrittenSnapshot reports whether a Backup with no recorded snapshot id
// may nevertheless have left a snapshot in the repository (it ran, or finished
// without its id being readable), as opposed to one that never got that far.
func mayHaveWrittenSnapshot(b *gameplanev1alpha1.Backup) bool {
	switch b.Status.Phase {
	case gameplanev1alpha1.BackupPhaseRunning, gameplanev1alpha1.BackupPhaseSucceeded:
		return true
	case gameplanev1alpha1.BackupPhaseFailed:
		return b.Status.Message == snapshotUnavailableMsg
	}
	return false
}

// pinnedByRestore reports whether a non-terminal Restore in b's namespace uses
// b as its source, either by reference or by the snapshot id it pinned.
func (r *BackupReconciler) pinnedByRestore(ctx context.Context, b *gameplanev1alpha1.Backup) (bool, error) {
	var restores gameplanev1alpha1.RestoreList
	if err := r.List(ctx, &restores, client.InNamespace(b.Namespace)); err != nil {
		return false, fmt.Errorf("list restores for snapshot forget: %w", err)
	}
	return snapshotPinned(b, &restores), nil
}

func snapshotPinned(b *gameplanev1alpha1.Backup, restores *gameplanev1alpha1.RestoreList) bool {
	for i := range restores.Items {
		rs := &restores.Items[i]
		if rs.Namespace != b.Namespace || rs.Status.Phase == gameplanev1alpha1.RestorePhaseSucceeded ||
			rs.Status.Phase == gameplanev1alpha1.RestorePhaseFailed {
			continue
		}
		if rs.Spec.BackupRef.Name == b.Name ||
			(rs.Status.SnapshotID != "" && rs.Status.SnapshotID == b.Status.SnapshotID) {
			return true
		}
	}
	return false
}

// snapshotForgotten records a successful forget and releases the finalizer.
func (r *BackupReconciler) snapshotForgotten(ctx context.Context, b *gameplanev1alpha1.Backup) (ctrl.Result, error) {
	msg := fmt.Sprintf("restic snapshot %s forgotten from the repository", b.Status.SnapshotID)
	if err := r.setSnapshotForgottenCondition(ctx, b, metav1.ConditionTrue, "Forgotten", msg); err != nil {
		return ctrl.Result{}, err
	}
	r.recordEvent(b, corev1.EventTypeNormal, "SnapshotForgotten", msg)
	return r.releaseSnapshotFinalizer(ctx, b)
}

// abandonSnapshotForget gives up on forgetting the snapshot: it records a
// Warning event and SnapshotForgotten=False, then releases the finalizer so the
// Backup can go. The snapshot remains in the repository, named in the event.
func (r *BackupReconciler) abandonSnapshotForget(
	ctx context.Context, b *gameplanev1alpha1.Backup, reason string,
) (ctrl.Result, error) {
	msg := fmt.Sprintf("snapshot %s was not forgotten and remains in the repository: %s",
		b.Status.SnapshotID, reason)
	ctrl.LoggerFrom(ctx).Info("releasing backup snapshot finalizer without forgetting the snapshot",
		"backup", b.Name, "reason", reason)
	r.recordEvent(b, corev1.EventTypeWarning, "SnapshotForgetAbandoned", msg)
	if err := r.setSnapshotForgottenCondition(ctx, b, metav1.ConditionFalse, "ForgetAbandoned", msg); err != nil {
		// Best effort: the Warning event above already carries the same facts,
		// and failing here must not block the delete.
		ctrl.LoggerFrom(ctx).Error(err, "record SnapshotForgotten=False; releasing anyway", "backup", b.Name)
	}
	return r.releaseSnapshotFinalizer(ctx, b)
}

// releaseSnapshotFinalizer removes BackupSnapshotFinalizer. Once it was the
// last finalizer the object is gone, so a NotFound from the Update is success.
func (r *BackupReconciler) releaseSnapshotFinalizer(
	ctx context.Context, b *gameplanev1alpha1.Backup,
) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(b, gameplanev1alpha1.BackupSnapshotFinalizer)
	if err := r.Update(ctx, b); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("release snapshot finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// setSnapshotForgottenCondition upserts the SnapshotForgotten condition. The
// status subresource accepts writes while the Backup is being deleted.
func (r *BackupReconciler) setSnapshotForgottenCondition(
	ctx context.Context, b *gameplanev1alpha1.Backup, status metav1.ConditionStatus, reason, msg string,
) error {
	cond := metav1.Condition{
		Type:               conditionSnapshotForgotten,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: b.Generation,
	}
	// upsertCondition rewrites a matching entry in place, so hand it a copy to
	// be able to tell whether anything changed.
	newConds := upsertCondition(append([]metav1.Condition(nil), b.Status.Conditions...), cond)
	if sameConditions(b.Status.Conditions, newConds) {
		return nil
	}
	b.Status.Conditions = newConds
	if err := r.Status().Update(ctx, b); err != nil {
		return fmt.Errorf("update %s condition: %w", conditionSnapshotForgotten, err)
	}
	return nil
}

// jobFailureMessage returns the message of a Job's Failed condition.
func jobFailureMessage(job *batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue && c.Message != "" {
			return c.Message
		}
	}
	return "no failure detail reported"
}

func forgetJobName(repoName string) string {
	name := repoName + forgetJobSuffix
	if len(name) <= maxForgetJobNameLen {
		return name
	}
	sum := sha256.Sum256([]byte(repoName))
	prefix := strings.TrimRight(repoName[:maxForgetJobNameLen-len(forgetJobSuffix)-9], "-.")
	return fmt.Sprintf("%s-%x%s", prefix, sum[:4], forgetJobSuffix)
}

func (r *BackupReconciler) maintenancePod(secret, script string) corev1.PodSpec {
	nonRoot := true
	uid := int64(65532)

	return corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyNever,
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot:   &nonRoot,
			RunAsUser:      &uid,
			RunAsGroup:     &uid,
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Containers: []corev1.Container{{
			Name:    "restic",
			Image:   resticImageOrDefault(r.ResticImage),
			Command: []string{"/bin/sh", "-c"},
			Args:    []string{script},
			Env:     resticEnv(secret),
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("50m"),
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: r.forgetMemoryLimit(),
				},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "cache", MountPath: "/tmp"},
			},
			SecurityContext: resticContainerSecurityContext(),
		}},
		Volumes: []corev1.Volume{{
			Name:         "cache",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		}},
	}
}

func (r *BackupReconciler) forgetMemoryLimit() resource.Quantity {
	if r.ForgetMemoryLimit.IsZero() {
		return resource.MustParse(DefaultForgetJobMemoryLimit)
	}
	return r.ForgetMemoryLimit
}
