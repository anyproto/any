package api

import "time"

// KeyRequestCreate is the body of POST /v1/key-requests. Unknown fields are
// ignored, so a newer tool can ask an older server.
type KeyRequestCreate struct {
	// App is the slug of the tool, by the rule of KeyCreateRequest.App. To ask
	// for more spaces for a key, it must be the app of that key.
	App string `json:"app" validate:"required"`
	// Name is what the user sees: at most 100 characters, without control
	// characters and line breaks. Nothing verifies it.
	Name string `json:"name" validate:"required"`
	// Wanted is what the tool needs a space for, at most 10. A tool that
	// needs none leaves it out.
	Wanted []WantedSpace `json:"wanted,omitempty"`
}

// WantedSpace is one use the tool has for a space.
type WantedSpace struct {
	// Bundle is the id of the bundle that marks a space for this use:
	// app:<app>/<use>, such as app:any-agents/team. The use is written by the
	// rule of an app.
	Bundle string `json:"bundle" validate:"required"`
	// Title tells the user what the space is for, by the rule of Name.
	Title  string `json:"title" validate:"required"`
	Access string `json:"access" enums:"read,write" validate:"required"`
}

// KeyRequestCreated is the reply to POST /v1/key-requests. No other reply
// has the secret.
type KeyRequestCreated struct {
	Id string `json:"id"`
	// Secret collects the answer (POST /v1/key-requests/:id/collect).
	Secret string `json:"secret"`
	// Code is for the user to compare with the one the app or the terminal
	// shows. It opens nothing.
	Code string `json:"code"`
	// ExpiresAt is when the request ends, answered or not.
	ExpiresAt time.Time `json:"expiresAt"`
}

// KeyRequest is a request that waits for the owner's answer.
type KeyRequest struct {
	Id   string `json:"id"`
	Code string `json:"code"`
	App  string `json:"app"`
	Name string `json:"name"`
	// KeyId is set when a tool asks for more spaces for the key it has.
	KeyId     string        `json:"keyId,omitempty"`
	Wanted    []WantedSpace `json:"wanted"`
	CreatedAt time.Time     `json:"createdAt"`
	ExpiresAt time.Time     `json:"expiresAt"`
}

// SpaceMarks is an active space of the account with the marks it carries.
type SpaceMarks struct {
	SpaceId string `json:"spaceId"`
	Name    string `json:"name"`
	// Shared reports whether somebody else is in the space. It is absent while
	// the server does not know, as for a space that has not arrived on this
	// device; Bundles is empty then. A one-to-one space is always shared.
	Shared *bool `json:"shared,omitempty"`
	// Bundles has the marks of all apps, app:<app>/<use>. Any member who can
	// write in the space may have set them.
	Bundles []string `json:"bundles"`
}

// KeyRequestListResponse is the body of GET /v1/key-requests, oldest first.
type KeyRequestListResponse struct {
	Requests []KeyRequest `json:"requests"`
	// Spaces has the spaces to choose from. Empty when no request waits.
	Spaces []SpaceMarks `json:"spaces"`
	// Syncing: this device has not seen all spaces and marks yet.
	Syncing bool `json:"syncing"`
}

// The two answers to a request.
const (
	KeyRequestAllow = "allow"
	KeyRequestDeny  = "deny"
)

// KeyRequestAnswer is the body of PUT /v1/key-requests/:id. What it names
// counts, not what the tool asked for. A new key opens that and the spaces it
// creates; a key the tool already has keeps the rest of what it opens.
type KeyRequestAnswer struct {
	Decision string `json:"decision" enums:"allow,deny" validate:"required"`
	// AllSpaces gives the key every space of the account, also a future one,
	// but never the tech space.
	AllSpaces string `json:"allSpaces,omitempty" enums:"read,write"`
	// Spaces gives it single spaces. An entry wins over AllSpaces.
	Spaces []ChosenSpace `json:"spaces,omitempty"`
}

// ChosenSpace is one space the owner gives to a tool.
type ChosenSpace struct {
	KeySpace
	// Bundles names the uses the space is for, by the `bundle` of the
	// request.
	Bundles []string `json:"bundles,omitempty"`
}

// KeyCollectRequest is the body of POST /v1/key-requests/:id/collect.
type KeyCollectRequest struct {
	Secret string `json:"secret" validate:"required"`
}

// Values of KeyCollectResponse.Status. A denied request is an error.
const (
	KeyRequestWaiting = "waiting"
	KeyRequestAllowed = "allowed"
)

// KeyCollectResponse is the reply to a collect. While the request waits it
// has the status alone.
type KeyCollectResponse struct {
	Status string `json:"status" enums:"waiting,allowed"`
	// Key is the new key, in this reply only. Absent when the tool asked for
	// more spaces for the key it has: that one goes on.
	Key string `json:"key,omitempty"`
	KeyMeResponse
}

// KeyMeResponse is the body of GET /v1/keys/me.
type KeyMeResponse struct {
	KeyInfo
	// Wanted has an entry for each bundle the tool ever asked a space for
	// with this key.
	Wanted []WantedAnswer `json:"wanted,omitempty"`
}

// The states of a WantedAnswer.
const (
	// WantedApproved: the key has a space for this use.
	WantedApproved = "approved"
	// WantedNotApproved: a space of the account is marked for it, and the user
	// has not given it to the key for this use.
	WantedNotApproved = "not_approved"
	// WantedNone: no space of the account is marked for it, so the tool
	// creates one.
	WantedNone = "none"
	// WantedSyncing: none is known, but this device has not seen all spaces
	// yet; ask GET /v1/keys/me later.
	WantedSyncing = "syncing"
)

// WantedAnswer is what became of one WantedSpace.
type WantedAnswer struct {
	Bundle string `json:"bundle"`
	State  string `json:"state" enums:"approved,not_approved,none,syncing"`
	// Spaces is empty unless the state is approved.
	Spaces []ApprovedSpace `json:"spaces"`
}

// ApprovedSpace is a space of the key that serves the use.
type ApprovedSpace struct {
	KeySpace
	// Installed reports whether the space carries the bundle on this device.
	Installed bool `json:"installed"`
	// Shared reports whether somebody else is in the space. It is absent while
	// the server does not know.
	Shared *bool `json:"shared,omitempty"`
}

// EventKeyRequestCreated is the device-scope event for a new request. It
// carries nothing: every app with full access reads the bus.
const EventKeyRequestCreated = "key_request.created"

const (
	// ErrKeyRequestNotFound — no request with this id waits for that call: it
	// has ended, was answered or collected, or the secret is wrong. 404.
	ErrKeyRequestNotFound = "key_request.not_found"
	// ErrKeyRequestDenied — the user denied the request. 403.
	ErrKeyRequestDenied = "key_request.denied"
	// ErrKeyRequestTooMany — too many requests wait for an answer. 429.
	ErrKeyRequestTooMany = "key_request.too_many"
	// ErrFromWebPage — a request for a key has an Origin header, as one from
	// a web page does. 403.
	ErrFromWebPage = "request.from_web_page"
)
