package reconciler

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/sebastianfs82/pgadminwatcher/internal/client"
)

// fakeClient implements ClientAPI for unit tests.
type fakeClient struct {
	groups  map[string]int // name → id
	servers []client.Server

	createGroupCount int
	createCount      int
	updateCount      int
	deleteCount      int

	createErr error
	updateErr error
	deleteErr error

	sslMode    string
	lastCreate client.ServerSpec
	lastUpdate client.ServerUpdate
}

func (f *fakeClient) FindOrCreateServerGroup(name string) (int, error) {
	if id, ok := f.groups[name]; ok {
		return id, nil
	}
	f.createGroupCount++
	id := len(f.groups) + 1
	if f.groups == nil {
		f.groups = map[string]int{}
	}
	f.groups[name] = id
	return id, nil
}

func (f *fakeClient) ListAllServers() ([]client.Server, error) {
	return f.servers, nil
}

func (f *fakeClient) GetSSLMode(_, _ int) (string, error) {
	return f.sslMode, nil
}

func (f *fakeClient) CreateServer(groupID int, spec client.ServerSpec) (int, error) {
	f.createCount++
	f.lastCreate = spec
	if f.createErr != nil {
		return 0, f.createErr
	}
	id := len(f.servers) + 1
	f.servers = append(f.servers, client.Server{
		ID: id, Name: spec.Name, Host: spec.Host, Port: spec.Port, DB: spec.DB,
		Username: spec.Username, Comment: spec.Comment, GroupID: groupID,
	})
	f.sslMode = spec.SSLMode
	return id, nil
}

func (f *fakeClient) UpdateServer(_, _ int, u client.ServerUpdate) error {
	f.updateCount++
	f.lastUpdate = u
	return f.updateErr
}

func (f *fakeClient) DeleteServer(groupID, serverID int) error {
	f.deleteCount++
	if f.deleteErr != nil {
		return f.deleteErr
	}
	var kept []client.Server
	for _, s := range f.servers {
		if s.ID != serverID {
			kept = append(kept, s)
		}
	}
	f.servers = kept
	return nil
}

var discardLogger = slog.New(slog.NewTextHandler(noopWriter{}, nil))

type noopWriter struct{}

func (noopWriter) Write(p []byte) (int, error) { return len(p), nil }

// --- ServerName tests ---

func TestServerName_UsesLabelWhenPresent(t *testing.T) {
	c := ContainerInfo{Name: "container-name", Labels: map[string]string{
		"pgadmin.name": "My Server",
	}}
	if got := ServerName(c); got != "My Server" {
		t.Errorf("got %q, want %q", got, "My Server")
	}
}

func TestServerName_FallsBackToContainerName(t *testing.T) {
	c := ContainerInfo{Name: "my-postgres", Labels: map[string]string{}}
	if got := ServerName(c); got != "my-postgres" {
		t.Errorf("got %q, want %q", got, "my-postgres")
	}
}

// --- buildSpec tests ---

func TestBuildSpec_DefaultsFromContainerName(t *testing.T) {
	fc := &fakeClient{groups: map[string]int{"Servers": 1}}
	r := New(fc, "Servers", discardLogger)
	req, group, err := r.buildSpec(ContainerInfo{
		Name: "mydb",
		Labels: map[string]string{
			"pgadmin.enabled": "true",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.Name != "mydb" {
		t.Errorf("name: got %q, want %q", req.Name, "mydb")
	}
	if req.Host != "mydb" {
		t.Errorf("host: got %q, want %q", req.Host, "mydb")
	}
	if req.Port != 5432 {
		t.Errorf("port: got %d, want 5432", req.Port)
	}
	if req.DB != "postgres" {
		t.Errorf("db: got %q, want %q", req.DB, "postgres")
	}
	if req.SSLMode != "prefer" {
		t.Errorf("sslmode: got %q, want %q", req.SSLMode, "prefer")
	}
	if group != "Servers" {
		t.Errorf("group: got %q, want %q", group, "Servers")
	}
}

func TestBuildSpec_ExplicitValues(t *testing.T) {
	fc := &fakeClient{groups: map[string]int{"Production": 2}}
	r := New(fc, "Servers", discardLogger)
	req, group, err := r.buildSpec(ContainerInfo{
		Name: "container-name",
		Labels: map[string]string{
			"pgadmin.enabled":     "true",
			"pgadmin.name":        "Prod DB",
			"pgadmin.host":        "10.0.0.5",
			"pgadmin.port":        "5433",
			"pgadmin.database":    "myapp",
			"pgadmin.username":    "appuser",
			"pgadmin.ssl_mode":    "require",
			"pgadmin.description": "Production database",
			"pgadmin.group":       "Production",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.Name != "Prod DB" {
		t.Errorf("name: got %q, want %q", req.Name, "Prod DB")
	}
	if req.Host != "10.0.0.5" {
		t.Errorf("host: got %q, want %q", req.Host, "10.0.0.5")
	}
	if req.Port != 5433 {
		t.Errorf("port: got %d, want 5433", req.Port)
	}
	if req.DB != "myapp" {
		t.Errorf("db: got %q, want %q", req.DB, "myapp")
	}
	if req.Username != "appuser" {
		t.Errorf("username: got %q, want %q", req.Username, "appuser")
	}
	if req.SSLMode != "require" {
		t.Errorf("sslmode: got %q, want %q", req.SSLMode, "require")
	}
	if group != "Production" {
		t.Errorf("group: got %q, want %q", group, "Production")
	}
}

func TestBuildSpec_InvalidPort(t *testing.T) {
	r := New(&fakeClient{}, "Servers", discardLogger)
	_, _, err := r.buildSpec(ContainerInfo{
		Name: "mydb",
		Labels: map[string]string{
			"pgadmin.enabled": "true",
			"pgadmin.port":    "not-a-number",
		},
	})
	if err == nil {
		t.Fatal("expected error for invalid port")
	}
}

// --- Reconcile tests ---

func TestReconcile_SkipsContainerWithoutLabel(t *testing.T) {
	fc := &fakeClient{}
	r := New(fc, "Servers", discardLogger)
	err := r.Reconcile(ContainerInfo{
		Name:   "mydb",
		Labels: map[string]string{},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.createCount != 0 {
		t.Errorf("expected no create calls, got %d", fc.createCount)
	}
}

func TestReconcile_CreatesNewServer(t *testing.T) {
	fc := &fakeClient{groups: map[string]int{"Servers": 1}}
	r := New(fc, "Servers", discardLogger)
	err := r.Reconcile(ContainerInfo{
		Name:   "mydb",
		Labels: map[string]string{"pgadmin.enabled": "true"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.createCount != 1 {
		t.Errorf("expected 1 create call, got %d", fc.createCount)
	}
}

func TestReconcile_UpdatesExistingServer(t *testing.T) {
	existing := client.Server{
		ID:      10,
		Name:    "mydb",
		Comment: managedByMarker + " old description",
		GroupID: 1,
	}
	fc := &fakeClient{
		groups:  map[string]int{"Servers": 1},
		servers: []client.Server{existing},
	}
	r := New(fc, "Servers", discardLogger)
	err := r.Reconcile(ContainerInfo{
		Name:   "mydb",
		Labels: map[string]string{"pgadmin.enabled": "true"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.updateCount != 1 {
		t.Errorf("expected 1 update call, got %d", fc.updateCount)
	}
	if fc.createCount != 0 {
		t.Errorf("expected no create calls, got %d", fc.createCount)
	}
}

func pgContainer(labels map[string]string) ContainerInfo {
	labels["pgadmin.enabled"] = "true"
	return ContainerInfo{Name: "mydb", Labels: labels}
}

func reconcile(t *testing.T, r *Reconciler, labels map[string]string) {
	t.Helper()
	if err := r.Reconcile(pgContainer(labels)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func TestReconcile_UnchangedServerIsNotUpdated(t *testing.T) {
	fc := &fakeClient{}
	r := New(fc, "Servers", discardLogger)
	reconcile(t, r, map[string]string{})
	reconcile(t, r, map[string]string{})
	if fc.createCount != 1 || fc.updateCount != 0 {
		t.Errorf("got %d creates and %d updates, want 1 and 0", fc.createCount, fc.updateCount)
	}
}

func TestReconcile_SendsOnlyChangedFields(t *testing.T) {
	fc := &fakeClient{}
	r := New(fc, "Servers", discardLogger)
	reconcile(t, r, map[string]string{})
	reconcile(t, r, map[string]string{"pgadmin.group": "Dev", "pgadmin.ssl_mode": "require"})
	u := fc.lastUpdate
	if u.GroupID == nil || *u.GroupID != 2 || u.SSLMode == nil || *u.SSLMode != "require" {
		t.Errorf("group and SSL mode should change: %+v", u)
	}
	u.GroupID, u.SSLMode = nil, nil
	if !u.IsEmpty() {
		t.Errorf("unexpected extra changes: %+v", u)
	}
}

func TestReconcile_PasswordIsSentOnceAndOnChange(t *testing.T) {
	fc := &fakeClient{}
	r := New(fc, "Servers", discardLogger)
	for i, step := range []struct {
		password string
		updates  int
	}{{"one", 1}, {"one", 1}, {"two", 2}, {"", 2}} {
		labels := map[string]string{}
		if step.password != "" {
			labels["pgadmin.password"] = step.password
		}
		reconcile(t, r, labels)
		if fc.updateCount != step.updates {
			t.Fatalf("step %d: got %d updates, want %d", i, fc.updateCount, step.updates)
		}
	}
	if fc.lastUpdate.Password == nil || *fc.lastUpdate.Password != "two" {
		t.Error("the changed password was not sent")
	}
}

func TestReconcile_PasswordIsRetriedAfterFailure(t *testing.T) {
	fc := &fakeClient{updateErr: errors.New("unavailable")}
	r := New(fc, "Servers", discardLogger)
	c := pgContainer(map[string]string{"pgadmin.password": "pw"})
	if err := r.Reconcile(c); err == nil {
		t.Fatal("expected an error")
	}
	fc.updateErr = nil
	if err := r.Reconcile(c); err != nil {
		t.Fatal(err)
	}
	if fc.createCount != 1 || fc.updateCount != 2 {
		t.Errorf("got %d creates and %d updates, want 1 and 2", fc.createCount, fc.updateCount)
	}
}

func TestReconcile_PasswordIsSentAgainAfterRecreation(t *testing.T) {
	fc := &fakeClient{}
	r := New(fc, "Servers", discardLogger)
	labels := map[string]string{"pgadmin.password": "pw"}
	reconcile(t, r, labels)
	if err := r.Remove("mydb"); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, labels) // gets the same ID again
	if fc.updateCount != 2 {
		t.Errorf("got %d password updates, want 2", fc.updateCount)
	}
}

// --- Remove tests ---

func TestRemove_DeletesManagedServer(t *testing.T) {
	srv := client.Server{
		ID:      5,
		Name:    "mydb",
		Comment: managedByMarker + " desc",
		GroupID: 1,
	}
	fc := &fakeClient{servers: []client.Server{srv}}
	r := New(fc, "Servers", discardLogger)
	if err := r.Remove("mydb"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.deleteCount != 1 {
		t.Errorf("expected 1 delete call, got %d", fc.deleteCount)
	}
}

func TestRemove_NoopForUnmanagedServer(t *testing.T) {
	srv := client.Server{
		ID:      5,
		Name:    "mydb",
		Comment: "user managed, no marker",
		GroupID: 1,
	}
	fc := &fakeClient{servers: []client.Server{srv}}
	r := New(fc, "Servers", discardLogger)
	if err := r.Remove("mydb"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.deleteCount != 0 {
		t.Errorf("expected no delete calls for unmanaged server, got %d", fc.deleteCount)
	}
}

func TestRemove_NoopWhenServerMissing(t *testing.T) {
	fc := &fakeClient{servers: []client.Server{}}
	r := New(fc, "Servers", discardLogger)
	if err := r.Remove("nonexistent"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.deleteCount != 0 {
		t.Errorf("expected no delete calls, got %d", fc.deleteCount)
	}
}

// --- CleanupOrphans tests ---

func TestCleanupOrphans_DeletesStaleServer(t *testing.T) {
	stale := client.Server{
		ID:      3,
		Name:    "stale-db",
		Comment: managedByMarker + " old",
		GroupID: 1,
	}
	active := client.Server{
		ID:      4,
		Name:    "active-db",
		Comment: managedByMarker + " running",
		GroupID: 1,
	}
	fc := &fakeClient{servers: []client.Server{stale, active}}
	r := New(fc, "Servers", discardLogger)
	if err := r.CleanupOrphans([]string{"active-db"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.deleteCount != 1 {
		t.Errorf("expected 1 delete call, got %d", fc.deleteCount)
	}
}

func TestCleanupOrphans_SkipsUnmanagedServers(t *testing.T) {
	unmanaged := client.Server{
		ID:      7,
		Name:    "manual-server",
		Comment: "manually added",
		GroupID: 1,
	}
	fc := &fakeClient{servers: []client.Server{unmanaged}}
	r := New(fc, "Servers", discardLogger)
	if err := r.CleanupOrphans([]string{}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fc.deleteCount != 0 {
		t.Errorf("expected no delete calls for unmanaged server, got %d", fc.deleteCount)
	}
}

// --- isManaged / managedComment tests ---

func TestIsManaged(t *testing.T) {
	tests := []struct {
		comment string
		want    bool
	}{
		{managedByMarker + " some text", true},
		{managedByMarker, true},
		{"some other comment", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isManaged(tt.comment); got != tt.want {
			t.Errorf("isManaged(%q) = %v, want %v", tt.comment, got, tt.want)
		}
	}
}
