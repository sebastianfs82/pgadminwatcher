package client

// ServerGroup represents a pgAdmin 4 server group.
type ServerGroup struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Server is an entry of pgAdmin's server list. The list does not include the
// SSL mode; use Client.GetSSLMode for that.
type Server struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	DB       string `json:"db"`
	Username string `json:"username"`
	Comment  string `json:"comment"`
	GroupID  int    `json:"gid"`
}

// ServerSpec is the desired state of a new server connection.
type ServerSpec struct {
	Name     string
	Host     string
	Port     int
	DB       string
	Username string
	SSLMode  string
	Comment  string
}

// ServerUpdate carries the fields to change on an existing server. Nil fields
// are left untouched: pgAdmin refuses some fields (such as the maintenance
// database) while the server is connected, even if their value is unchanged.
type ServerUpdate struct {
	Host     *string
	Port     *int
	DB       *string
	Username *string
	SSLMode  *string
	Comment  *string
	GroupID  *int
	// Password is stored encrypted by pgAdmin for the logged-in user.
	Password *string
}

// IsEmpty reports whether the update changes nothing.
func (u ServerUpdate) IsEmpty() bool {
	return u == ServerUpdate{}
}

// connectionParam is one entry of pgAdmin's connection_params list.
type connectionParam struct {
	Name  string `json:"name"`
	Value any    `json:"value"`
}

// connectionParamsChange is the shape pgAdmin expects when updating
// connection_params.
type connectionParamsChange struct {
	Changed []connectionParam `json:"changed"`
}

// createServerRequest is the body of a create call.
type createServerRequest struct {
	Name             string            `json:"name"`
	Host             string            `json:"host"`
	Port             int               `json:"port"`
	DB               string            `json:"db"`
	Username         string            `json:"username"`
	Comment          string            `json:"comment"`
	ConnectNow       bool              `json:"connect_now"`
	ConnectionParams []connectionParam `json:"connection_params"`
}

// updateServerRequest is the body of an update call.
type updateServerRequest struct {
	Host             *string                 `json:"host,omitempty"`
	Port             *int                    `json:"port,omitempty"`
	DB               *string                 `json:"db,omitempty"`
	Username         *string                 `json:"username,omitempty"`
	Comment          *string                 `json:"comment,omitempty"`
	GroupID          *int                    `json:"gid,omitempty"`
	Password         *string                 `json:"password,omitempty"`
	SavePassword     *int                    `json:"save_password,omitempty"`
	ConnectionParams *connectionParamsChange `json:"connection_params,omitempty"`
}

// serverProperties is the part of the single-server response we use.
type serverProperties struct {
	ConnectionParams []connectionParam `json:"connection_params"`
}

// nodeResponse is returned by create calls. pgAdmin sends the ID as a string.
type nodeResponse struct {
	Node struct {
		ID string `json:"_id"`
	} `json:"node"`
}

// statusResponse is pgAdmin's generic JSON envelope. Some failures are
// reported with HTTP 200 and success=0.
type statusResponse struct {
	Success  *int   `json:"success"`
	ErrorMsg string `json:"errormsg"`
}
