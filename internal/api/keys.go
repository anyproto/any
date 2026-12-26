package api

import "time"

// What a key may do in a space. Write includes read.
const (
	KeyAccessRead  = "read"
	KeyAccessWrite = "write"
)

// KeyAccess is what a key opens. With nothing set the key has no space
// yet; it can still create one, which then is its own.
type KeyAccess struct {
	// FullAccess opens what an app token opens: everything but the owner's
	// operations. Excludes the other two.
	FullAccess bool `json:"fullAccess,omitempty"`
	// AllSpaces gives the key every space of the account, also a future one,
	// but never the tech space.
	AllSpaces string `json:"allSpaces,omitempty" enums:"read,write"`
	// Spaces gives it single spaces. An entry wins over AllSpaces.
	Spaces []KeySpace `json:"spaces,omitempty"`
}

// KeySpace is one space of a key.
type KeySpace struct {
	SpaceId string `json:"spaceId" validate:"required"`
	Access  string `json:"access" enums:"read,write" validate:"required"`
}

// KeyCreateRequest is the body of POST /v1/keys.
type KeyCreateRequest struct {
	Name string `json:"name" validate:"required"`
	// App is the slug of the tool the key is for: lowercase letters, digits
	// and "-", at most 64 characters. It never changes. Empty for a key
	// that belongs to no app.
	App string `json:"app,omitempty"`
	KeyAccess
}

// KeyChangeRequest is the body of PUT /v1/keys/:id: the whole new name and
// access of the key.
type KeyChangeRequest struct {
	Name string `json:"name" validate:"required"`
	KeyAccess
}

// KeyInfo describes a key, without its text. GET /v1/keys/me answers an app
// token with FullAccess alone.
type KeyInfo struct {
	Id   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	App  string `json:"app,omitempty"`
	KeyAccess
	CreatedAt time.Time `json:"createdAt,omitzero"`
	// LastUsedAt is absent on a key that was never used.
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

// KeyCreateResponse carries a new key. The server keeps only its hash, so
// no other reply ever has the text.
type KeyCreateResponse struct {
	Key string `json:"key"`
	KeyInfo
}

// KeyListResponse is the body of GET /v1/keys, oldest key first.
type KeyListResponse struct {
	Keys []KeyInfo `json:"keys"`
}

// ErrKeyNotFound — no key of the open account has this id. 404.
const ErrKeyNotFound = "key.not_found"
