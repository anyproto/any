package api

import "time"

// AuthPairStartRequest is the POST /v1/auth/pair body.
type AuthPairStartRequest struct {
	// Mode selects whether this joining device displays an ANYPAIR1
	// token ("display") or scans the holder's token ("scan").
	Mode string `json:"mode" validate:"required" enums:"display,scan"`
	// Payload is the ANYPAIR1 pairing token (required for "scan",
	// forbidden for "display").
	Payload string `json:"payload,omitempty"`
	// DeviceName is an optional display name for this joining device
	// shown to the holder during approval and seeded into the device
	// registry on first boot.
	DeviceName string `json:"deviceName,omitempty"`
}

// DevicePairStartRequest is the POST /v1/devices/pair body.
type DevicePairStartRequest struct {
	// Mode selects whether this holder displays an ANYPAIR1 token
	// ("display") or scans the joiner's token ("scan").
	Mode string `json:"mode" validate:"required" enums:"display,scan"`
	// Payload is the ANYPAIR1 pairing token (required for "scan",
	// forbidden for "display").
	Payload string `json:"payload,omitempty"`
}

// PairStartResponse is the 201 Created reply from POST /v1/auth/pair
// and POST /v1/devices/pair.
type PairStartResponse struct {
	ExpiresAt time.Time `json:"expiresAt"`
	PairingId string    `json:"pairingId"`
	Mode      string    `json:"mode" enums:"display,scan"`
	// Payload is the uppercase ANYPAIR1 token when Mode is "display".
	Payload string `json:"payload,omitempty"`
}

// PairCodeRequest is the POST /v1/auth/pair/:id/code body.
type PairCodeRequest struct {
	// Code is the 6-digit verification code displayed by the holder.
	Code string `json:"code" validate:"required"`
}

// PairOffer is the account identity offered by the holder before grant.
type PairOffer struct {
	AccountId   string `json:"accountId"`
	AccountName string `json:"accountName,omitempty"`
	NetworkId   string `json:"networkId"`
}

// PairPeerInfo is the self-reported joining device info shown to the holder.
type PairPeerInfo struct {
	Name    string `json:"name"`
	OS      string `json:"os,omitempty"`
	Version string `json:"version,omitempty"`
}

// AuthPairSnapshot is the GET /v1/auth/pair/:id and SSE snapshot payload.
// Payload is omitted on SSE frames; the account seed is never serialized.
type AuthPairSnapshot struct {
	ExpiresAt time.Time  `json:"expiresAt"`
	Offer     *PairOffer `json:"offer,omitempty"`
	Error     *APIError  `json:"error,omitempty"`
	PairingId string     `json:"pairingId"`
	Mode      string     `json:"mode" enums:"display,scan"`
	State     string     `json:"state" enums:"waiting,connected,awaiting_code,offered,granted,completed,failed"`
	Payload   string     `json:"payload,omitempty"`
	AccountId string     `json:"accountId,omitempty"`
	PeerId    string     `json:"peerId,omitempty"`
}

// AuthPairClaimResponse is the one-shot POST /v1/auth/pair/:id/claim
// reply on managed servers.
type AuthPairClaimResponse struct {
	AccountId string `json:"accountId"`
	// AccountKey is the base64-encoded 32-byte Ed25519 account seed.
	AccountKey string `json:"accountKey"`
}

// DevicePairSnapshot is the GET /v1/devices/pair/:id and SSE snapshot
// payload. Payload and Code are omitted on SSE frames.
type DevicePairSnapshot struct {
	ExpiresAt time.Time     `json:"expiresAt"`
	Peer      *PairPeerInfo `json:"peer,omitempty"`
	Error     *APIError     `json:"error,omitempty"`
	PairingId string        `json:"pairingId"`
	Mode      string        `json:"mode" enums:"display,scan"`
	State     string        `json:"state" enums:"waiting,awaiting_approval,awaiting_code,awaiting_accept,granted,completed,failed"`
	Payload   string        `json:"payload,omitempty"`
	Code      string        `json:"code,omitempty"`
	PeerId    string        `json:"peerId,omitempty"`
	KeySent   bool          `json:"keySent"`
}

// DevicePairConfirmResponse is the POST /v1/devices/pair/:id/confirm reply.
type DevicePairConfirmResponse struct {
	// Code is the 6-digit verification code to display to the user.
	Code string `json:"code"`
}
