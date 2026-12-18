package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	csrfHeader     = "X-pgA-CSRFToken"
	requestTimeout = 30 * time.Second
	maxErrorBody   = 500
)

// ErrLoginRejected is returned when pgAdmin does not accept the credentials.
// It is permanent: pgAdmin locks an account after a few failed logins (three
// by default), so the client never retries rejected credentials.
var ErrLoginRejected = errors.New("pgAdmin rejected the login: check PGADMIN_EMAIL and PGADMIN_PASSWORD, " +
	"that the account is an unlocked internal one without MFA, then restart pgadminwatcher")

var (
	// loginTokenRe finds the CSRF token embedded in the login page.
	loginTokenRe = regexp.MustCompile(`"csrfToken":\s*"([^"]+)"`)
	// sessionTokenRe finds the CSRF token in /browser/js/utils.js.
	sessionTokenRe = regexp.MustCompile(`\['csrf_token'\]\s*=\s*'([^']+)'`)
)

// Client talks to the HTTP endpoints used by pgAdmin's own web interface,
// authenticating with a session cookie. It logs in again when the session ends.
type Client struct {
	baseURL  string
	email    string
	password string

	mu         sync.Mutex
	httpClient *http.Client
	csrfToken  string
	loggedIn   bool
	loginErr   error // set once the credentials have been rejected
}

// New creates a Client targeting baseURL, authenticated with the given credentials.
func New(baseURL, email, password string) (*Client, error) {
	c := &Client{baseURL: baseURL, email: email, password: password}
	if err := c.resetSession(); err != nil {
		return nil, err
	}
	return c, nil
}

// resetSession drops all cookies so a login starts from a clean session.
func (c *Client) resetSession() error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("create cookie jar: %w", err)
	}
	c.httpClient = &http.Client{
		Jar:     jar,
		Timeout: requestTimeout,
		// Redirects carry meaning here (login result, expired session).
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	c.loggedIn = false
	c.csrfToken = ""
	return nil
}

// login authenticates with pgAdmin and stores the session's CSRF token.
// Must be called with c.mu held.
func (c *Client) login() error {
	if c.loginErr != nil {
		return c.loginErr
	}
	if err := c.resetSession(); err != nil {
		return err
	}

	status, body, err := c.fetch(http.MethodGet, "/login", nil)
	if err != nil {
		return fmt.Errorf("load login page: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("load login page: %w", statusError(status, body))
	}
	m := loginTokenRe.FindSubmatch(body)
	if m == nil {
		return errors.New("no CSRF token found on the pgAdmin login page")
	}

	form := url.Values{}
	form.Set("email", c.email)
	form.Set("password", c.password)
	form.Set("csrf_token", string(m[1]))
	status, body, err = c.fetch(http.MethodPost, "/authenticate/login", form)
	if err != nil {
		return fmt.Errorf("log in: %w", err)
	}
	// pgAdmin redirects both on success and on failure.
	if !isRedirect(status) {
		return fmt.Errorf("log in: %w", statusError(status, body))
	}

	// Only a logged-in session may load this script; others are redirected.
	status, body, err = c.fetch(http.MethodGet, "/browser/js/utils.js", nil)
	if err != nil {
		return fmt.Errorf("load session token: %w", err)
	}
	if isRedirect(status) || status == http.StatusUnauthorized {
		c.loginErr = ErrLoginRejected
		return c.loginErr
	}
	if status != http.StatusOK {
		return fmt.Errorf("load session token: %w", statusError(status, body))
	}
	m = sessionTokenRe.FindSubmatch(body)
	if m == nil {
		return errors.New("no CSRF token found in the pgAdmin session")
	}

	c.csrfToken = string(m[1])
	c.loggedIn = true
	return nil
}

// fetch performs one login-related request, sending form (if any) URL-encoded.
func (c *Client) fetch(method, path string, form url.Values) (int, []byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.send(req)
}

// send executes the request and reads the whole response.
func (c *Client) send(req *http.Request) (int, []byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read response: %w", err)
	}
	return resp.StatusCode, body, nil
}

// do executes an authenticated API call and decodes the response into out
// (unless nil). If the session has ended it logs in again and retries once.
func (c *Client) do(method, path string, in, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.loggedIn {
		if err := c.login(); err != nil {
			return err
		}
	}

	status, body, err := c.call(method, path, in)
	if err != nil {
		return err
	}
	if sessionEnded(status, body) {
		if err := c.login(); err != nil {
			return fmt.Errorf("re-authenticate: %w", err)
		}
		if status, body, err = c.call(method, path, in); err != nil {
			return err
		}
	}

	if status != http.StatusOK {
		return statusError(status, body)
	}
	// Lists are arrays and do not decode into the envelope; that is fine.
	var envelope statusResponse
	if json.Unmarshal(body, &envelope) == nil && envelope.Success != nil && *envelope.Success == 0 {
		return fmt.Errorf("pgAdmin reported an error: %s", envelope.ErrorMsg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response JSON: %w", err)
	}
	return nil
}

// call builds and executes a single API request. pgAdmin checks the CSRF token
// on every method, including GET.
func (c *Client) call(method, path string, in any) (int, []byte, error) {
	var reader io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set(csrfHeader, c.csrfToken)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.send(req)
}

func isRedirect(status int) bool {
	return status >= 300 && status < 400
}

// sessionEnded reports whether a response means that a new login is needed:
// the session is gone, or pgAdmin restarted and lost the encryption key that
// it derives from the password at login.
func sessionEnded(status int, body []byte) bool {
	return status == http.StatusUnauthorized || isRedirect(status) ||
		(status == http.StatusServiceUnavailable && bytes.Contains(body, []byte("CRYPTKEY_MISSING")))
}

func statusError(status int, body []byte) error {
	if len(body) > maxErrorBody {
		body = body[:maxErrorBody]
	}
	return fmt.Errorf("unexpected HTTP %d: %s", status, body)
}

// --- Server Groups ---

// ListServerGroups returns all server groups of the logged-in user.
func (c *Client) ListServerGroups() ([]ServerGroup, error) {
	var groups []ServerGroup
	err := c.do(http.MethodGet, "/browser/server_group/obj/", nil, &groups)
	return groups, err
}

// CreateServerGroup creates a new server group and returns its ID.
func (c *Client) CreateServerGroup(name string) (int, error) {
	var resp nodeResponse
	body := map[string]string{"name": name}
	if err := c.do(http.MethodPost, "/browser/server_group/obj/", body, &resp); err != nil {
		return 0, err
	}
	return resp.id()
}

// FindOrCreateServerGroup returns the ID of the group with the given name,
// creating it if it does not already exist.
func (c *Client) FindOrCreateServerGroup(name string) (int, error) {
	groups, err := c.ListServerGroups()
	if err != nil {
		return 0, fmt.Errorf("list server groups: %w", err)
	}
	for _, g := range groups {
		if g.Name == name {
			return g.ID, nil
		}
	}
	id, err := c.CreateServerGroup(name)
	if err != nil {
		return 0, fmt.Errorf("create server group %q: %w", name, err)
	}
	return id, nil
}

func (r nodeResponse) id() (int, error) {
	id, err := strconv.Atoi(r.Node.ID)
	if err != nil {
		return 0, fmt.Errorf("unexpected ID %q in pgAdmin response", r.Node.ID)
	}
	return id, nil
}

// --- Servers ---

func serverPath(groupID, serverID int) string {
	return fmt.Sprintf("/browser/server/obj/%d/%d", groupID, serverID)
}

// ListAllServers returns all server entries across all server groups.
func (c *Client) ListAllServers() ([]Server, error) {
	groups, err := c.ListServerGroups()
	if err != nil {
		return nil, fmt.Errorf("list server groups: %w", err)
	}
	var all []Server
	for _, g := range groups {
		var servers []Server
		path := fmt.Sprintf("/browser/server/obj/%d/", g.ID)
		if err := c.do(http.MethodGet, path, nil, &servers); err != nil {
			return nil, fmt.Errorf("list servers in group %d (%s): %w", g.ID, g.Name, err)
		}
		all = append(all, servers...)
	}
	return all, nil
}

// GetSSLMode returns the SSL mode of a server, or "" if none is set.
func (c *Client) GetSSLMode(groupID, serverID int) (string, error) {
	var props serverProperties
	if err := c.do(http.MethodGet, serverPath(groupID, serverID), nil, &props); err != nil {
		return "", err
	}
	for _, p := range props.ConnectionParams {
		if p.Name == "sslmode" {
			mode, _ := p.Value.(string)
			return mode, nil
		}
	}
	return "", nil
}

// CreateServer creates a server connection in the given group and returns its
// ID. pgAdmin only stores a password on create if it can connect immediately,
// so passwords are set with UpdateServer instead.
func (c *Client) CreateServer(groupID int, spec ServerSpec) (int, error) {
	body := createServerRequest{
		Name:             spec.Name,
		Host:             spec.Host,
		Port:             spec.Port,
		DB:               spec.DB,
		Username:         spec.Username,
		Comment:          spec.Comment,
		ConnectionParams: []connectionParam{{Name: "sslmode", Value: spec.SSLMode}},
	}
	var resp nodeResponse
	path := fmt.Sprintf("/browser/server/obj/%d/", groupID)
	if err := c.do(http.MethodPost, path, body, &resp); err != nil {
		return 0, err
	}
	return resp.id()
}

// UpdateServer applies the non-nil fields of u to an existing server.
func (c *Client) UpdateServer(groupID, serverID int, u ServerUpdate) error {
	body := updateServerRequest{
		Host:     u.Host,
		Port:     u.Port,
		DB:       u.DB,
		Username: u.Username,
		Comment:  u.Comment,
		GroupID:  u.GroupID,
		Password: u.Password,
	}
	if u.Password != nil {
		save := 1
		body.SavePassword = &save
	}
	if u.SSLMode != nil {
		body.ConnectionParams = &connectionParamsChange{
			Changed: []connectionParam{{Name: "sslmode", Value: *u.SSLMode}},
		}
	}
	return c.do(http.MethodPut, serverPath(groupID, serverID), body, nil)
}

// DeleteServer removes a server connection.
func (c *Client) DeleteServer(groupID, serverID int) error {
	return c.do(http.MethodDelete, serverPath(groupID, serverID), nil, nil)
}
