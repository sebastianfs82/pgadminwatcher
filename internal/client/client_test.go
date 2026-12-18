package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testEmail    = "admin@test.com"
	testPassword = "secret"
	loginToken   = "login-token"
)

// fakePgAdmin mimics the login flow and response shapes of pgAdmin 9.20.
type fakePgAdmin struct {
	t          *testing.T
	logins     int
	session    string // currently valid session cookie
	utilsCode  int    // when set, /browser/js/utils.js fails with this status
	lastMethod string
	lastPath   string
	lastBody   map[string]any
	api        http.HandlerFunc
}

func newFake(t *testing.T, api http.HandlerFunc) (*fakePgAdmin, *httptest.Server) {
	t.Helper()
	f := &fakePgAdmin{t: t, api: api}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePgAdmin) authenticated(r *http.Request) bool {
	c, err := r.Cookie("pga4_session")
	return err == nil && f.session != "" && c.Value == f.session
}

func (f *fakePgAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/login":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_, _ = fmt.Fprintf(w, `<script>{"csrfToken": "%s", "x": 1}</script>`, loginToken)
	case "/authenticate/login":
		f.logins++
		if r.FormValue("csrf_token") == loginToken && r.FormValue("email") == testEmail && r.FormValue("password") == testPassword {
			f.session = fmt.Sprintf("session-%d", f.logins)
			http.SetCookie(w, &http.Cookie{Name: "pga4_session", Value: f.session, Path: "/"})
			http.Redirect(w, r, "/browser/", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	case "/browser/js/utils.js":
		if f.utilsCode != 0 {
			w.WriteHeader(f.utilsCode)
			return
		}
		if !f.authenticated(r) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		_, _ = fmt.Fprintf(w, "  pgAdmin['csrf_token'] = 'token-for-%s';\n", f.session)
	default:
		if !f.authenticated(r) || r.Header.Get(csrfHeader) != "token-for-"+f.session {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.lastMethod, f.lastPath, f.lastBody = r.Method, r.URL.Path, nil
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			if err := json.Unmarshal(data, &f.lastBody); err != nil {
				f.t.Errorf("invalid request JSON: %v", err)
			}
		}
		f.api(w, r)
	}
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func newClient(t *testing.T, url, password string) *Client {
	t.Helper()
	c, err := New(url, testEmail, password)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestLogin_SessionIsReused(t *testing.T) {
	f, srv := newFake(t, respond(200, `[{"id":1,"name":"Servers"},{"id":2,"name":"Dev"}]`))
	c := newClient(t, srv.URL, testPassword)
	for range 2 {
		groups, err := c.ListServerGroups()
		if err != nil {
			t.Fatalf("ListServerGroups: %v", err)
		}
		if len(groups) != 2 || groups[1].Name != "Dev" {
			t.Errorf("unexpected groups: %+v", groups)
		}
	}
	if f.logins != 1 {
		t.Errorf("logins: got %d, want 1", f.logins)
	}
}

func TestLogin_RejectedCredentialsAreNotRetried(t *testing.T) {
	f, srv := newFake(t, respond(200, `[]`))
	c := newClient(t, srv.URL, "wrong")
	for range 5 {
		if _, err := c.ListServerGroups(); !errors.Is(err, ErrLoginRejected) {
			t.Fatalf("got error %v, want ErrLoginRejected", err)
		}
	}
	if f.logins != 1 {
		t.Errorf("login attempts: got %d, want 1 (pgAdmin locks the account)", f.logins)
	}
}

func TestLogin_ServerErrorIsRetried(t *testing.T) {
	f, srv := newFake(t, respond(200, `[]`))
	f.utilsCode = http.StatusBadGateway
	c := newClient(t, srv.URL, testPassword)
	if _, err := c.ListServerGroups(); err == nil || errors.Is(err, ErrLoginRejected) {
		t.Fatalf("got error %v, want a temporary one", err)
	}
	f.utilsCode = 0
	if _, err := c.ListServerGroups(); err != nil {
		t.Fatalf("expected recovery, got %v", err)
	}
}

func TestDo_LogsInAgainWhenSessionEnds(t *testing.T) {
	f, srv := newFake(t, respond(200, `[]`))
	c := newClient(t, srv.URL, testPassword)
	if _, err := c.ListServerGroups(); err != nil {
		t.Fatal(err)
	}
	f.session = "" // pgAdmin forgot the session
	if _, err := c.ListServerGroups(); err != nil {
		t.Fatalf("after session loss: %v", err)
	}
	if f.logins != 2 {
		t.Errorf("logins: got %d, want 2", f.logins)
	}
}

func TestDo_LogsInAgainWhenCryptKeyIsMissing(t *testing.T) {
	calls := 0
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			respond(503, `{"success":0,"info":"CRYPTKEY_MISSING"}`)(w, r)
			return
		}
		respond(200, `{"node":{"_id":"1"}}`)(w, r)
	})
	c := newClient(t, srv.URL, testPassword)
	if _, err := c.CreateServer(1, ServerSpec{Name: "db"}); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Errorf("logins: got %d, want 2", f.logins)
	}
}

func TestDo_ReportsFailures(t *testing.T) {
	tests := map[string]http.HandlerFunc{
		"error status":          respond(500, "boom"),
		"forbidden":             respond(403, `{"success":0,"errormsg":"boom"}`),
		"failure with HTTP 200": respond(200, `{"success":0,"errormsg":"boom"}`),
	}
	for name, api := range tests {
		t.Run(name, func(t *testing.T) {
			f, srv := newFake(t, api)
			err := newClient(t, srv.URL, testPassword).DeleteServer(1, 2)
			if err == nil || !strings.Contains(err.Error(), "boom") {
				t.Errorf("got %v, want an error mentioning boom", err)
			}
			if f.logins != 1 {
				t.Errorf("logins: got %d, want 1", f.logins)
			}
		})
	}
}

func TestFindOrCreateServerGroup(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			respond(200, `{"node":{"_id":"7","label":"New"}}`)(w, r)
			return
		}
		respond(200, `[{"id":2,"name":"Dev"}]`)(w, r)
	})
	c := newClient(t, srv.URL, testPassword)
	if id, err := c.FindOrCreateServerGroup("Dev"); err != nil || id != 2 {
		t.Errorf("existing group: got %d, %v", id, err)
	}
	if id, err := c.FindOrCreateServerGroup("New"); err != nil || id != 7 {
		t.Errorf("new group: got %d, %v", id, err)
	}
	if f.lastBody["name"] != "New" {
		t.Errorf("unexpected body: %v", f.lastBody)
	}
}

func TestListAllServers(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/browser/server_group/obj/" {
			respond(200, `[{"id":3,"name":"Dev"}]`)(w, r)
			return
		}
		respond(200, `[{"id":1,"name":"t1","host":null,"port":5432,"db":"postgres","username":"u","gid":3,"group-name":"Dev","comment":null}]`)(w, r)
	})
	servers, err := newClient(t, srv.URL, testPassword).ListAllServers()
	if err != nil {
		t.Fatal(err)
	}
	want := Server{ID: 1, Name: "t1", Port: 5432, DB: "postgres", Username: "u", GroupID: 3}
	if len(servers) != 1 || servers[0] != want {
		t.Errorf("got %+v, want %+v", servers, want)
	}
}

func TestGetSSLMode(t *testing.T) {
	_, srv := newFake(t, respond(200, `{"id":1,"gid":"2","connection_params":[{"name":"connect_timeout","value":10},{"name":"sslmode","value":"require"}]}`))
	mode, err := newClient(t, srv.URL, testPassword).GetSSLMode(2, 1)
	if err != nil || mode != "require" {
		t.Errorf("got %q, %v", mode, err)
	}
}

func TestCreateServer(t *testing.T) {
	f, srv := newFake(t, respond(200, `{"node":{"_id":"42","_pid":1}}`))
	id, err := newClient(t, srv.URL, testPassword).CreateServer(1, ServerSpec{Name: "db", SSLMode: "prefer"})
	if err != nil || id != 42 {
		t.Fatalf("got %d, %v", id, err)
	}
	if f.lastPath != "/browser/server/obj/1/" {
		t.Errorf("path: %s", f.lastPath)
	}
	if got := fmt.Sprint(f.lastBody["connection_params"]); got != "[map[name:sslmode value:prefer]]" {
		t.Errorf("connection_params: %s", got)
	}
}

func TestUpdateServer_SendsOnlyChanges(t *testing.T) {
	f, srv := newFake(t, respond(200, `{"node":{"_id":"1"}}`))
	password, mode := "pw", "require"
	err := newClient(t, srv.URL, testPassword).UpdateServer(1, 1, ServerUpdate{Password: &password, SSLMode: &mode})
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(f.lastBody)
	want := "map[connection_params:map[changed:[map[name:sslmode value:require]]] password:pw save_password:1]"
	if f.lastMethod != http.MethodPut || got != want {
		t.Errorf("got %s %s, want PUT %s", f.lastMethod, got, want)
	}
}
