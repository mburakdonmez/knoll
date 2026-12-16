package model

import (
	"encoding/json"
	"time"
)

// AdminUser is one row of GET /api/v1/admin/users (relay operator only).
type AdminUser struct {
	User       User       `json:"user"`
	Disabled   bool       `json:"disabled"`
	Operator   bool       `json:"operator"`
	Teams      int        `json:"teams"` // teams the user is a member of
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
}

// AdminUserRequest is PATCH /api/v1/admin/users/{id}. Disabling a user ends
// their sessions and API tokens stop working.
type AdminUserRequest struct {
	Disabled *bool `json:"disabled,omitempty"`
}

// AdminUsage is GET /api/v1/admin/usage: totals of the whole relay.
type AdminUsage struct {
	Users       int `json:"users"`
	Teams       int `json:"teams"`
	Nodes       int `json:"nodes"` // registrations (a node in two teams counts twice)
	OnlineNodes int `json:"online_nodes"`
	Dens        int `json:"dens"`
	PaidTeams   int `json:"paid_teams"`
	PaidSeats   int `json:"paid_seats"`
}

// AdminUserCreateRequest is POST /api/v1/admin/users. The user gets no
// password. Team (id or slug) given: the user joins it with Role (default
// member). Else the user gets an own team, like a signup.
type AdminUserCreateRequest struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	Team  string `json:"team,omitempty"`
	Role  Role   `json:"role,omitempty"`
}

// AdminLoginLink is a one-time login link for a user. Opening it signs
// the user in and confirms the email.
type AdminLoginLink struct {
	User      *AdminUser `json:"user,omitempty"`
	LoginLink string     `json:"login_link"`
	ExpiresAt time.Time  `json:"expires_at"`
}

// What a user delete does to one team of the user (AdminUserTeam.OnDelete).
const (
	OnDeleteLeave   = "leave"   // the user leaves the team
	OnDeleteDelete  = "delete"  // the user is the only member: the team goes too
	OnDeleteBlocked = "blocked" // the user is the last owner and other members stay
)

// AdminUserTeam is one team of a user in AdminUserDetail.
type AdminUserTeam struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Role     Role   `json:"role"`
	Members  int    `json:"members"`
	Nodes    int    `json:"nodes"`
	Dens     int    `json:"dens"`
	OnDelete string `json:"on_delete"` // OnDeleteLeave, OnDeleteDelete or OnDeleteBlocked
}

// AdminUserDetail is GET /api/v1/admin/users/{id}.
type AdminUserDetail struct {
	AdminUser
	NoPassword bool            `json:"no_password"`
	Teams      []AdminUserTeam `json:"teams"`
	Dens       int             `json:"dens"` // dens that the user created
}

// AdminTeam is one row of GET /api/v1/admin/teams.
type AdminTeam struct {
	Team
	Owners []User `json:"owners"`
	// EntranceLimits is the override of the relay default limits of public
	// and link entrances (relay feature entrance_limits). Nil: the default applies.
	EntranceLimits *EntranceLimits `json:"entrance_limits,omitempty"`
}

// AdminTeamRequest is PATCH /api/v1/admin/teams/{team}. An empty Name keeps
// the name. EntranceLimits: absent keeps the override, null clears it, an
// object sets it (relay feature entrance_limits).
type AdminTeamRequest struct {
	Name           string          `json:"name,omitempty"`
	EntranceLimits json.RawMessage `json:"entrance_limits,omitempty"`
}

// AdminTeamCreateRequest is POST /api/v1/admin/teams. OwnerID is a user id
// or an email; empty means the caller. An empty Slug comes from the name.
type AdminTeamCreateRequest struct {
	Name    string `json:"name"`
	Slug    string `json:"slug,omitempty"`
	OwnerID string `json:"owner_id,omitempty"`
}

// InstallInfo is GET /api/v1/relay/install: what the Add a node dialog shows.
type InstallInfo struct {
	Version     string   `json:"version,omitempty"` // the release the relay serves; empty for a development build
	ScriptURL   string   `json:"script_url"`        // <public URL>/install.sh
	PSScriptURL string   `json:"ps_script_url"`     // <public URL>/install.ps1
	ReleaseBase string   `json:"release_base"`      // <public URL>/releases, for --base
	Ready       bool     `json:"ready"`             // the signed SHA256SUMS of Version loaded
	Error       string   `json:"error,omitempty"`   // why not ready
	Files       []string `json:"files,omitempty"`   // the file names in SHA256SUMS
}

// AdminOwnerRequest is POST /api/v1/admin/teams/{team}/owner. User is a
// user id or an email.
type AdminOwnerRequest struct {
	User string `json:"user"`
}

// AdminSettings is GET and PATCH /api/v1/admin/settings.
type AdminSettings struct {
	Signup       string `json:"signup"`        // the signup mode that applies now
	SignupFlag   string `json:"signup_flag"`   // the --signup flag
	SignupStored bool   `json:"signup_stored"` // a stored value replaces the flag
	PublicURL    string `json:"public_url"`
	OwnerEmail   string `json:"owner_email"` // the email of the relay operator
	Plans        bool   `json:"plans"`
}

// AdminSettingsRequest is PATCH /api/v1/admin/settings. Signup "" removes
// the stored value, so the --signup flag applies again.
type AdminSettingsRequest struct {
	Signup *string `json:"signup,omitempty"`
}
