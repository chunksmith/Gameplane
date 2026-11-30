package controller

import (
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func readyPod(name, revision string, since time.Duration) *corev1.Pod {
	at := metav1.NewTime(time.Now().Add(-since))
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"rev": revision}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: at},
			{Type: corev1.ContainersReady, Status: corev1.ConditionTrue, LastTransitionTime: at},
		}},
	}
}

func currentIs(revision string) func(*corev1.Pod) bool {
	return func(pod *corev1.Pod) bool { return pod.Labels["rev"] == revision }
}

func TestRolloutPlanDeletesHighestOldPod(t *testing.T) {
	pods := map[string]*corev1.Pod{
		"set-0": readyPod("set-0", "old", time.Hour),
		"set-1": readyPod("set-1", "old", time.Hour),
		"set-2": readyPod("set-2", "new", time.Hour),
	}
	doomed, requeue := rolloutPlan("set", 0, 3, pods, currentIs("new"), always, nil, 20*time.Second)
	if len(doomed) != 1 || doomed[0].Name != "set-1" || requeue != rolloutRequeue {
		t.Fatalf("doomed=%v requeue=%v", doomed, requeue)
	}
	pods["set-2"] = readyPod("set-2", "new", 5*time.Second)
	doomed, requeue = rolloutPlan("set", 0, 3, pods, currentIs("new"), always, nil, 20*time.Second)
	if len(doomed) != 0 || requeue <= 0 {
		t.Fatalf("waits for minReady: doomed=%v requeue=%v", doomed, requeue)
	}
}

func always(*corev1.Pod) bool { return true }

func restartedAt(pod *corev1.Pod, at string) *corev1.Pod {
	pod.Annotations = map[string]string{restartedAtAnnotation: at}
	return pod
}

func TestManualRolloutWaitsForRestartRequest(t *testing.T) {
	manual := map[string]string{rolloutModeAnnotation: rolloutModeManual}
	crashLoop := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	pods := map[string]*corev1.Pod{
		"set-0": readyPod("set-0", "old", time.Hour),
		"set-1": withGame(readyPod("set-1", "old", time.Hour), corev1.ContainerStatus{RestartCount: 1, State: crashLoop}),
		"set-2": readyPod("set-2", "old", time.Hour),
		"set-3": readyPod("set-3", "new", time.Hour),
	}
	doomed, _ := rolloutPlan("set", 0, 4, pods, currentIs("new"), rolloutDue(manual, nil), map[string]bool{"set-2": true}, 0)
	if names := podNames(doomed); !slices.Equal(names, []string{"set-1", "set-2"}) {
		t.Fatalf("image change only replaces restarting and held replicas, doomed=%v", names)
	}

	requested := map[string]string{restartedAtAnnotation: "t1"}
	doomed, _ = rolloutPlan("set", 0, 4, pods, currentIs("new"), rolloutDue(manual, requested), nil, 0)
	if names := podNames(doomed); !slices.Equal(names, []string{"set-1", "set-2"}) {
		t.Fatalf("rollout restart rolls from the highest ordinal, doomed=%v", names)
	}

	for _, name := range []string{"set-0", "set-1", "set-2"} {
		restartedAt(pods[name], "t1")
	}
	pods["set-1"] = restartedAt(readyPod("set-1", "old", time.Hour), "t1")
	if doomed, requeue := rolloutPlan("set", 0, 4, pods, currentIs("new"), rolloutDue(manual, requested), nil, 0); len(doomed) != 0 || requeue != 0 {
		t.Fatalf("restarted pods stay until they restart again, doomed=%v requeue=%v", podNames(doomed), requeue)
	}
	if doomed, _ := rolloutPlan("set", 0, 4, pods, currentIs("new"), rolloutDue(nil, requested), nil, 0); len(podNames(doomed)) != 1 {
		t.Fatalf("automatic mode keeps rolling, doomed=%v", podNames(doomed))
	}
}

func podNames(pods []*corev1.Pod) []string {
	var names []string
	for _, pod := range pods {
		names = append(names, pod.Name)
	}
	return names
}

func withGame(pod *corev1.Pod, status corev1.ContainerStatus) *corev1.Pod {
	status.Name = gameContainerName
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{status}
	return pod
}

func TestRolloutPlanReplacesRestartingOldPodsFirst(t *testing.T) {
	started, booting := true, false
	crashLoop := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	pods := map[string]*corev1.Pod{
		"set-0": withGame(readyPod("set-0", "old", time.Hour), corev1.ContainerStatus{RestartCount: 2, State: crashLoop}),
		"set-1": withGame(readyPod("set-1", "old", time.Hour), corev1.ContainerStatus{RestartCount: 1, State: running, Started: &booting}),
		"set-2": withGame(readyPod("set-2", "old", time.Hour), corev1.ContainerStatus{RestartCount: 3, State: running, Started: &started}),
		"set-3": withGame(readyPod("set-3", "old", time.Hour), corev1.ContainerStatus{State: running, Started: &booting}),
		"set-4": withGame(readyPod("set-4", "old", time.Hour), corev1.ContainerStatus{RestartCount: 1, State: crashLoop}),
		"set-5": withGame(readyPod("set-5", "new", time.Hour), corev1.ContainerStatus{RestartCount: 1, State: crashLoop}),
		"set-6": readyPod("set-6", "old", time.Hour),
	}
	doomed, requeue := rolloutPlan("set", 0, 7, pods, currentIs("new"), always, map[string]bool{"set-4": true}, 0)
	if names := podNames(doomed); !slices.Equal(names, []string{"set-0", "set-1", "set-6"}) || requeue != rolloutRequeue {
		t.Fatalf("doomed=%v requeue=%v", podNames(doomed), requeue)
	}
}

func TestServingDuringRollout(t *testing.T) {
	oldPod := readyPod("set-0", "old", time.Hour)
	doomedPod := readyPod("set-1", "old", time.Hour)
	newPod := readyPod("set-2", "new", time.Minute)
	inputs := servingInputs{current: currentIs("new"), doomed: []*corev1.Pod{doomedPod}}

	if !inputs.serving(oldPod) || inputs.serving(doomedPod) || !inputs.serving(newPod) {
		t.Fatal("before an updated replica is available only the doomed pod stops serving")
	}
	inputs.updatedAvailable = true
	if inputs.serving(oldPod) || !inputs.serving(newPod) {
		t.Fatal("once an updated replica is available every old pod stops serving")
	}
	if enabled, decided := inputs.edgeEnabled(oldPod, false); !decided || enabled {
		t.Fatal("unserve edge follows serving")
	}
	if enabled, decided := inputs.edgeEnabled(oldPod, true); !decided || !enabled {
		t.Fatal("stop edge stays enabled while the pod runs")
	}
	terminating := oldPod.DeepCopy()
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	if _, decided := inputs.edgeEnabled(terminating, true); decided {
		t.Fatal("stop edge is left alone while the pod drains")
	}
	if enabled, decided := inputs.edgeEnabled(nil, true); !decided || enabled {
		t.Fatal("stop edge is disabled once the pod is gone")
	}
}
