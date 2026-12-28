package watcher

import (
	"context"
	"log/slog"
	"strings"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	dockerclient "github.com/docker/docker/client"

	"github.com/sebastianfs82/pgadminwatcher/internal/reconciler"
)

// dockerAPI is the subset of the Docker client used by the Watcher.
// *dockerclient.Client satisfies this interface.
type dockerAPI interface {
	ContainerList(ctx context.Context, opts container.ListOptions) ([]dockertypes.Container, error)
	ContainerInspect(ctx context.Context, containerID string) (dockertypes.ContainerJSON, error)
	Events(ctx context.Context, opts events.ListOptions) (<-chan events.Message, <-chan error)
}

// reconcilerAPI is the subset of *reconciler.Reconciler used by the Watcher.
type reconcilerAPI interface {
	Reconcile(container reconciler.ContainerInfo) error
	Remove(serverName string) error
	CleanupOrphans(runningServerNames []string) error
}

// Watcher listens to Docker events and reconciles pgAdmin server connections.
type Watcher struct {
	docker            dockerAPI
	reconciler        reconcilerAPI
	logger            *slog.Logger
	deleteOnStop      bool
	reconcileInterval time.Duration
}

// New creates a Watcher. reconcileInterval sets how often a full reconciliation
// is run in addition to event-driven reconciliation; 0 disables the periodic run.
func New(dockerClient *dockerclient.Client, rec *reconciler.Reconciler, logger *slog.Logger, deleteOnStop bool, reconcileInterval time.Duration) *Watcher {
	return &Watcher{
		docker:            dockerClient,
		reconciler:        rec,
		logger:            logger,
		deleteOnStop:      deleteOnStop,
		reconcileInterval: reconcileInterval,
	}
}

// Run performs an initial reconciliation of all running containers, then
// watches Docker events until the context is cancelled or an error occurs.
// The caller should restart Run on non-context errors to handle reconnects.
func (w *Watcher) Run(ctx context.Context) error {
	w.logger.Info("performing initial reconciliation of running containers")
	if err := w.reconcileRunning(ctx); err != nil {
		// Log but don't abort — we still want to watch live events.
		w.logger.Error("initial reconciliation failed", "error", err)
	}

	f := filters.NewArgs(
		filters.Arg("type", string(events.ContainerEventType)),
	)
	eventCh, errCh := w.docker.Events(ctx, events.ListOptions{Filters: f})

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if w.reconcileInterval > 0 {
		ticker = time.NewTicker(w.reconcileInterval)
		defer ticker.Stop()
		tickCh = ticker.C
	}

	w.logger.Info("watching Docker events")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errCh:
			return err
		case event, ok := <-eventCh:
			if !ok {
				return nil
			}
			w.handleEvent(ctx, event)
		case <-tickCh:
			w.logger.Debug("running periodic reconciliation")
			if err := w.reconcileRunning(ctx); err != nil {
				w.logger.Error("periodic reconciliation failed", "error", err)
			}
		}
	}
}

// handleEvent dispatches a Docker container event to the appropriate action.
func (w *Watcher) handleEvent(ctx context.Context, event events.Message) {
	shortID := shortID(string(event.Actor.ID))
	name := event.Actor.Attributes["name"]

	switch event.Action {
	case events.ActionStart:
		w.logger.Debug("container started", "id", shortID, "name", name)
		info, err := w.inspectContainer(ctx, string(event.Actor.ID))
		if dockerclient.IsErrNotFound(err) {
			// Short-lived containers (--rm) can be gone before they are inspected.
			w.logger.Debug("container is already gone, skipping",
				"id", shortID, "name", name)
			return
		}
		if err != nil {
			w.logger.Error("inspect container on start",
				"id", shortID, "name", name, "error", err)
			return
		}
		if err := w.reconciler.Reconcile(*info); err != nil {
			w.logger.Error("reconcile container",
				"id", shortID, "name", name, "error", err)
		}

	case events.ActionDie:
		w.logger.Debug("container died", "id", shortID, "name", name)
		if !w.deleteOnStop {
			// When not deleting on stop, leave the pgAdmin entry in place so
			// users can still see the connection while the container is offline.
			w.logger.Debug("deleteOnStop disabled, keeping pgAdmin server entry",
				"id", shortID, "name", name)
			return
		}
		// Inspect the stopped container to resolve the server name, which may
		// differ from the container name when pgadmin.name is set.
		srvName := name // fallback: container name == server name
		if info, err := w.inspectContainer(ctx, string(event.Actor.ID)); dockerclient.IsErrNotFound(err) {
			// Normal for containers removed right after they stop (--rm, recreate).
			w.logger.Debug("container is already gone, using container name as server name",
				"id", shortID, "name", name)
		} else if err != nil {
			w.logger.Warn("could not inspect container on die, using container name as server name",
				"id", shortID, "name", name, "error", err)
		} else {
			srvName = reconciler.ServerName(*info)
		}
		if err := w.reconciler.Remove(srvName); err != nil {
			w.logger.Error("remove pgAdmin server connection on container die",
				"id", shortID, "name", name, "error", err)
		}
	}
}

// reconcileRunning reconciles all currently running containers.
// When deleteOnStop is enabled, orphaned server connections are deleted;
// otherwise they are left untouched.
func (w *Watcher) reconcileRunning(ctx context.Context) error {
	containers, err := w.docker.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return err
	}

	var runningServerNames []string
	inspectFailed := false
	for _, c := range containers {
		info, err := w.inspectContainer(ctx, c.ID)
		if err != nil {
			w.logger.Error("inspect container during reconcile",
				"id", shortID(c.ID), "error", err)
			inspectFailed = true
			continue
		}

		if c.State != "running" {
			continue
		}

		if err := w.reconciler.Reconcile(*info); err != nil {
			w.logger.Warn("reconcile existing container",
				"id", shortID(c.ID), "name", info.Name, "error", err)
		}
		// Track the server name so orphan cleanup knows which connections are active.
		if info.Labels["pgadmin.enabled"] == "true" {
			runningServerNames = append(runningServerNames, reconciler.ServerName(*info))
		}
	}

	// With an incomplete list, running containers would look like orphans.
	if w.deleteOnStop && !inspectFailed {
		if err := w.reconciler.CleanupOrphans(runningServerNames); err != nil {
			w.logger.Error("cleanup orphaned server connections", "error", err)
		}
	}

	return nil
}

// inspectContainer fetches full container details and returns a ContainerInfo.
func (w *Watcher) inspectContainer(ctx context.Context, containerID string) (*reconciler.ContainerInfo, error) {
	details, err := w.docker.ContainerInspect(ctx, containerID)
	if err != nil {
		return nil, err
	}

	var labels map[string]string
	if details.Config != nil {
		labels = details.Config.Labels
	}
	if labels == nil {
		labels = map[string]string{}
	}

	return &reconciler.ContainerInfo{
		ID:     containerID,
		Name:   strings.TrimPrefix(details.Name, "/"),
		Labels: labels,
	}, nil
}

// shortID returns the first 12 characters of a container ID for log output.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
