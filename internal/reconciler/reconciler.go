package reconciler

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/sebastianfs82/pgadminwatcher/internal/client"
)

const labelPrefix = "pgadmin."
const managedByMarker = "[pgadminwatcher]"
const defaultSSLMode = "prefer"
const defaultDatabase = "postgres"
const defaultPort = 5432

// ContainerInfo carries the relevant data extracted from a Docker container.
type ContainerInfo struct {
	// ID is the full 64-character Docker container ID.
	ID string
	// Name is the container name without the leading slash.
	Name string
	// Labels are the Docker labels set on the container.
	Labels map[string]string
}

// ClientAPI is the subset of the pgAdmin API client used by the Reconciler.
// *client.Client satisfies this interface.
type ClientAPI interface {
	FindOrCreateServerGroup(name string) (int, error)
	ListAllServers() ([]client.Server, error)
	GetSSLMode(groupID, serverID int) (string, error)
	CreateServer(groupID int, spec client.ServerSpec) (int, error)
	UpdateServer(groupID, serverID int, update client.ServerUpdate) error
	DeleteServer(groupID, serverID int) error
}

// Reconciler syncs Docker container labels with pgAdmin server connections.
type Reconciler struct {
	client       ClientAPI
	defaultGroup string
	logger       *slog.Logger
	// sentPasswords remembers the password last stored per server ID. pgAdmin
	// only returns passwords encrypted, so this is how changes are noticed.
	// It starts empty, so every password is stored once after a restart.
	sentPasswords map[int]string
}

// ServerName returns the pgAdmin server name for a container: the value of
// the pgadmin.name label if set, otherwise the container name.
func ServerName(c ContainerInfo) string {
	if n := c.Labels[labelPrefix+"name"]; n != "" {
		return n
	}
	return c.Name
}

// New creates a Reconciler using the provided pgAdmin client.
func New(c ClientAPI, defaultGroup string, logger *slog.Logger) *Reconciler {
	return &Reconciler{
		client:        c,
		defaultGroup:  defaultGroup,
		logger:        logger,
		sentPasswords: map[int]string{},
	}
}

// Reconcile creates or updates a pgAdmin server connection for the given
// container if it carries the pgadmin.enabled=true label.
func (r *Reconciler) Reconcile(container ContainerInfo) error {
	if container.Labels[labelPrefix+"enabled"] != "true" {
		return nil
	}

	spec, groupName, err := r.buildSpec(container)
	if err != nil {
		return fmt.Errorf("build server for container %q: %w", container.Name, err)
	}
	password := container.Labels[labelPrefix+"password"]

	groupID, err := r.client.FindOrCreateServerGroup(groupName)
	if err != nil {
		return fmt.Errorf("resolve server group %q for container %q: %w", groupName, container.Name, err)
	}

	existing, err := r.findManagedServer(spec.Name)
	if err != nil {
		return fmt.Errorf("look up existing server for container %q: %w", container.Name, err)
	}

	if existing == nil {
		r.logger.Info("creating pgAdmin server connection",
			"container", container.Name,
			"host", spec.Host,
			"group", groupName,
		)
		id, err := r.client.CreateServer(groupID, *spec)
		if err != nil {
			return fmt.Errorf("create server for container %q: %w", container.Name, err)
		}
		// pgAdmin may reuse the ID of a deleted server.
		delete(r.sentPasswords, id)
		if password == "" {
			return nil
		}
		return r.update(groupID, id, client.ServerUpdate{Password: &password})
	}

	sslMode, err := r.client.GetSSLMode(existing.GroupID, existing.ID)
	if err != nil {
		return fmt.Errorf("read server %d: %w", existing.ID, err)
	}
	update := diff(existing, sslMode, groupID, spec)
	if sent, ok := r.sentPasswords[existing.ID]; password != "" && (!ok || sent != password) {
		update.Password = &password
	}
	if update.IsEmpty() {
		r.logger.Debug("pgAdmin server connection is up to date",
			"container", container.Name, "server_id", existing.ID)
		return nil
	}

	r.logger.Info("updating pgAdmin server connection",
		"container", container.Name,
		"server_id", existing.ID,
	)
	return r.update(existing.GroupID, existing.ID, update)
}

// update applies the changes and remembers the password once it is stored.
func (r *Reconciler) update(groupID, serverID int, u client.ServerUpdate) error {
	if err := r.client.UpdateServer(groupID, serverID, u); err != nil {
		return fmt.Errorf("update server %d: %w", serverID, err)
	}
	if u.Password != nil {
		r.sentPasswords[serverID] = *u.Password
	}
	return nil
}

// diff returns the changes needed to bring an existing server to the desired state.
func diff(existing *client.Server, sslMode string, groupID int, spec *client.ServerSpec) client.ServerUpdate {
	return client.ServerUpdate{
		Host:     changed(existing.Host, spec.Host),
		Port:     changed(existing.Port, spec.Port),
		DB:       changed(existing.DB, spec.DB),
		Username: changed(existing.Username, spec.Username),
		SSLMode:  changed(sslMode, spec.SSLMode),
		Comment:  changed(existing.Comment, spec.Comment),
		GroupID:  changed(existing.GroupID, groupID),
	}
}

// changed returns a pointer to want if it differs from have, otherwise nil.
func changed[T comparable](have, want T) *T {
	if have == want {
		return nil
	}
	return &want
}

// Remove deletes the pgAdmin server connection with the given server name.
// If no such managed server exists the call is a no-op.
func (r *Reconciler) Remove(serverName string) error {
	existing, err := r.findManagedServer(serverName)
	if err != nil {
		return fmt.Errorf("look up server %q: %w", serverName, err)
	}
	if existing == nil {
		return nil
	}

	r.logger.Info("deleting pgAdmin server connection",
		"server_name", serverName,
		"server_id", existing.ID,
	)
	return r.client.DeleteServer(existing.GroupID, existing.ID)
}

// CleanupOrphans deletes managed server connections whose name is not present
// in runningServerNames. Called on startup (and periodically) to remove entries
// left over from containers that stopped while the watcher was offline.
func (r *Reconciler) CleanupOrphans(runningServerNames []string) error {
	running := make(map[string]struct{}, len(runningServerNames))
	for _, name := range runningServerNames {
		running[name] = struct{}{}
	}

	servers, err := r.client.ListAllServers()
	if err != nil {
		return fmt.Errorf("list all servers: %w", err)
	}

	for _, srv := range servers {
		if !isManaged(srv.Comment) {
			continue
		}
		if _, ok := running[srv.Name]; ok {
			continue
		}

		r.logger.Info("removing orphaned pgAdmin server connection",
			"server_id", srv.ID,
			"server_name", srv.Name,
		)
		if err := r.client.DeleteServer(srv.GroupID, srv.ID); err != nil {
			r.logger.Error("failed to delete orphaned server",
				"server_id", srv.ID,
				"error", err,
			)
		}
	}
	return nil
}

// findManagedServer searches all server groups for a managed server with the
// given name. Returns nil if no managed server with that name exists.
func (r *Reconciler) findManagedServer(name string) (*client.Server, error) {
	servers, err := r.client.ListAllServers()
	if err != nil {
		return nil, err
	}
	for i := range servers {
		if servers[i].Name == name && isManaged(servers[i].Comment) {
			return &servers[i], nil
		}
	}
	return nil, nil
}

// buildSpec translates container labels into a ServerSpec and the
// target group name.
func (r *Reconciler) buildSpec(container ContainerInfo) (*client.ServerSpec, string, error) {
	labels := container.Labels

	name := labels[labelPrefix+"name"]
	if name == "" {
		name = container.Name
	}

	host := labels[labelPrefix+"host"]
	if host == "" {
		host = container.Name
	}

	port := defaultPort
	if p := labels[labelPrefix+"port"]; p != "" {
		parsed, err := strconv.Atoi(p)
		if err != nil {
			return nil, "", fmt.Errorf("invalid %sport value %q: %w", labelPrefix, p, err)
		}
		port = parsed
	}

	db := labels[labelPrefix+"database"]
	if db == "" {
		db = defaultDatabase
	}

	username := labels[labelPrefix+"username"]
	if username == "" {
		username = "postgres"
	}

	sslMode := labels[labelPrefix+"ssl_mode"]
	if sslMode == "" {
		sslMode = defaultSSLMode
	}

	description := labels[labelPrefix+"description"]
	comment := managedComment(description)

	groupName := labels[labelPrefix+"group"]
	if groupName == "" {
		groupName = r.defaultGroup
	}

	return &client.ServerSpec{
		Name:     name,
		Host:     host,
		Port:     port,
		DB:       db,
		Username: username,
		SSLMode:  sslMode,
		Comment:  comment,
	}, groupName, nil
}

// managedComment builds the comment string stored on pgAdmin server entries.
// The managed-by marker is always prepended so we can identify our entries.
func managedComment(userDescription string) string {
	if userDescription == "" {
		return managedByMarker + " Managed by pgadminwatcher. Do not edit, changes will be overwritten!"
	}
	return managedByMarker + " " + userDescription
}

// isManaged reports whether a comment belongs to a server managed by pgadminwatcher.
func isManaged(comment string) bool {
	return strings.HasPrefix(comment, managedByMarker)
}
