package watcher

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"

	"github.com/sebastianfs82/pgadminwatcher/internal/reconciler"
)

// fakes ------------------------------------------------------------------

type fakeDocker struct {
	containers []dockertypes.Container
	inspectFn  func(id string) (dockertypes.ContainerJSON, error)
	eventsCh   chan events.Message
	errCh      chan error
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		eventsCh: make(chan events.Message),
		errCh:    make(chan error),
	}
}

func (f *fakeDocker) ContainerList(_ context.Context, _ container.ListOptions) ([]dockertypes.Container, error) {
	return f.containers, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string) (dockertypes.ContainerJSON, error) {
	if f.inspectFn != nil {
		return f.inspectFn(id)
	}
	return dockertypes.ContainerJSON{
		ContainerJSONBase: &dockertypes.ContainerJSONBase{
			ID:   id,
			Name: "/" + id,
		},
		Config: &container.Config{Labels: map[string]string{}},
	}, nil
}

func (f *fakeDocker) Events(_ context.Context, _ events.ListOptions) (<-chan events.Message, <-chan error) {
	return f.eventsCh, f.errCh
}

type fakeReconciler struct {
	reconciled   []reconciler.ContainerInfo
	removed      []string
	orphaned     [][]string
	reconcileErr error
	removeErr    error
}

func (f *fakeReconciler) Reconcile(c reconciler.ContainerInfo) error {
	f.reconciled = append(f.reconciled, c)
	return f.reconcileErr
}

func (f *fakeReconciler) Remove(serverName string) error {
	f.removed = append(f.removed, serverName)
	return f.removeErr
}

func (f *fakeReconciler) CleanupOrphans(names []string) error {
	f.orphaned = append(f.orphaned, names)
	return nil
}

var discardLogger = slog.New(slog.NewTextHandler(noopWriter{}, nil))

type noopWriter struct{}

func (noopWriter) Write(p []byte) (int, error) { return len(p), nil }

// newTestWatcher creates a Watcher with fake dependencies.
func newTestWatcher(d dockerAPI, r reconcilerAPI, deleteOnStop bool) *Watcher {
	return &Watcher{
		docker:            d,
		reconciler:        r,
		logger:            discardLogger,
		deleteOnStop:      deleteOnStop,
		reconcileInterval: 0, // disabled in tests
	}
}

// tests ------------------------------------------------------------------

func TestHandleEvent_StartReconciles(t *testing.T) {
	d := newFakeDocker()
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true)

	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{
			ContainerJSONBase: &dockertypes.ContainerJSONBase{ID: id, Name: "/mydb"},
			Config: &container.Config{
				Labels: map[string]string{"pgadmin.enabled": "true"},
			},
		}, nil
	}

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionStart,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
	})

	if len(r.reconciled) != 1 {
		t.Fatalf("expected 1 reconcile call, got %d", len(r.reconciled))
	}
	if r.reconciled[0].Name != "mydb" {
		t.Errorf("reconciled container name: got %q, want %q", r.reconciled[0].Name, "mydb")
	}
}

func TestHandleEvent_DieRemovesWhenDeleteOnStopTrue(t *testing.T) {
	d := newFakeDocker()
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true)

	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{
			ContainerJSONBase: &dockertypes.ContainerJSONBase{ID: id, Name: "/mydb"},
			Config:            &container.Config{Labels: map[string]string{}},
		}, nil
	}

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionDie,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
	})

	if len(r.removed) != 1 || r.removed[0] != "mydb" {
		t.Errorf("expected Remove(mydb), got %v", r.removed)
	}
}

func TestHandleEvent_DieDoesNothingWhenDeleteOnStopFalse(t *testing.T) {
	d := newFakeDocker()
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, false)

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionDie,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
	})

	if len(r.removed) != 0 {
		t.Errorf("expected no Remove calls when deleteOnStop=false, got %v", r.removed)
	}
}

func TestHandleEvent_DieUsesNameLabelForServerName(t *testing.T) {
	d := newFakeDocker()
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true)

	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{
			ContainerJSONBase: &dockertypes.ContainerJSONBase{ID: id, Name: "/container-name"},
			Config: &container.Config{
				Labels: map[string]string{"pgadmin.name": "Custom Server Name"},
			},
		}, nil
	}

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionDie,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "container-name"}},
	})

	if len(r.removed) != 1 || r.removed[0] != "Custom Server Name" {
		t.Errorf("expected Remove(Custom Server Name), got %v", r.removed)
	}
}

func TestHandleEvent_DieInspectError_FallsBackToContainerName(t *testing.T) {
	d := newFakeDocker()
	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{}, errors.New("daemon unavailable")
	}
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true)

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionDie,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
	})

	if len(r.removed) != 1 || r.removed[0] != "mydb" {
		t.Errorf("expected Remove(mydb) as fallback, got %v", r.removed)
	}
}

func TestHandleEvent_StartInspectError_DoesNotReconcile(t *testing.T) {
	d := newFakeDocker()
	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{}, errors.New("daemon unavailable")
	}
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true)

	w.handleEvent(context.Background(), events.Message{
		Action: events.ActionStart,
		Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
	})

	if len(r.reconciled) != 0 {
		t.Errorf("expected no reconcile calls on inspect error, got %d", len(r.reconciled))
	}
}

func TestReconcileRunning_ReconcilesSetsAndCleansOrphans(t *testing.T) {
	d := newFakeDocker()
	d.containers = []dockertypes.Container{
		{ID: "running-id-12345", State: "running"},
	}
	d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{
			ContainerJSONBase: &dockertypes.ContainerJSONBase{ID: id, Name: "/mydb"},
			Config: &container.Config{
				Labels: map[string]string{"pgadmin.enabled": "true"},
			},
		}, nil
	}

	r := &fakeReconciler{}
	w := newTestWatcher(d, r, true) // deleteOnStop=true triggers CleanupOrphans

	if err := w.reconcileRunning(context.Background()); err != nil {
		t.Fatalf("reconcileRunning: %v", err)
	}

	if len(r.reconciled) != 1 {
		t.Errorf("expected 1 reconcile call, got %d", len(r.reconciled))
	}
	if len(r.orphaned) != 1 {
		t.Errorf("expected 1 CleanupOrphans call, got %d", len(r.orphaned))
	}
	if len(r.orphaned[0]) != 1 || r.orphaned[0][0] != "mydb" {
		t.Errorf("CleanupOrphans: got %v, want [mydb]", r.orphaned[0])
	}
}

func TestReconcileRunning_NoCleanupWhenDeleteOnStopFalse(t *testing.T) {
	d := newFakeDocker()
	d.containers = []dockertypes.Container{
		{ID: "running-id-12345", State: "running"},
	}

	r := &fakeReconciler{}
	w := newTestWatcher(d, r, false) // deleteOnStop=false → no CleanupOrphans

	if err := w.reconcileRunning(context.Background()); err != nil {
		t.Fatalf("reconcileRunning: %v", err)
	}

	if len(r.orphaned) != 0 {
		t.Errorf("expected no CleanupOrphans calls when deleteOnStop=false, got %d", len(r.orphaned))
	}
}

func TestRun_CancelledContextReturns(t *testing.T) {
	d := newFakeDocker()
	r := &fakeReconciler{}
	w := newTestWatcher(d, r, false)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	err := w.Run(ctx)
	if err == nil || err.Error() != "context canceled" {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestReconcileRunning_SkipsOrphanCleanupWhenInspectFails(t *testing.T) {
	d := newFakeDocker()
	d.containers = []dockertypes.Container{{ID: "abc", State: "running"}}
	d.inspectFn = func(string) (dockertypes.ContainerJSON, error) {
		return dockertypes.ContainerJSON{}, errors.New("temporary failure")
	}
	r := &fakeReconciler{}
	if err := newTestWatcher(d, r, true).reconcileRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.orphaned) != 0 {
		t.Error("orphan cleanup must not run with an incomplete container list")
	}
}

// notFoundErr is what the Docker client treats as a "no such container" error.
type notFoundErr struct{}

func (notFoundErr) Error() string { return "No such container" }
func (notFoundErr) NotFound()     {}

func TestHandleEvent_GoneContainerIsNotLogged(t *testing.T) {
	for _, action := range []events.Action{events.ActionStart, events.ActionDie} {
		d := newFakeDocker()
		d.inspectFn = func(id string) (dockertypes.ContainerJSON, error) {
			return dockertypes.ContainerJSON{}, notFoundErr{}
		}
		r := &fakeReconciler{}
		w := newTestWatcher(d, r, true)
		var buf bytes.Buffer
		w.logger = slog.New(slog.NewTextHandler(&buf, nil)) // info level

		w.handleEvent(context.Background(), events.Message{
			Action: action,
			Actor:  events.Actor{ID: "abc123def456789", Attributes: map[string]string{"name": "mydb"}},
		})

		if buf.Len() != 0 {
			t.Errorf("%s: expected no log output, got %q", action, buf.String())
		}
		if len(r.reconciled) != 0 {
			t.Errorf("%s: expected no reconcile calls, got %d", action, len(r.reconciled))
		}
		// The server must still be handled by its container name.
		if action == events.ActionDie && (len(r.removed) != 1 || r.removed[0] != "mydb") {
			t.Errorf("expected mydb to be removed, got %v", r.removed)
		}
	}
}
