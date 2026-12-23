package api

// TokenRequest is the body of POST /v1/tokens.
type TokenRequest struct {
	// Name says who the token is for. It goes to the server log.
	Name string `json:"name" validate:"required"`
	// TiedToAccount makes the token end with the open account's session:
	// on logout, on an account switch and when the server stops.
	TiedToAccount bool `json:"tiedToAccount,omitempty"`
}

// TokenResponse carries a new token. The server keeps only its hash, so
// no other reply ever has it.
type TokenResponse struct {
	Token string `json:"token"`
}
