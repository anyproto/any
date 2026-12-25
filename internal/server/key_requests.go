package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/anyproto/any/internal/api"
)

const (
	// keyRequestTTL is the time for the owner to answer and for the tool to
	// collect.
	keyRequestTTL = 5 * time.Minute
	// maxKeyRequests is how many may wait for an answer at once.
	maxKeyRequests = 5
)

var (
	errKeyRequestNotFound = errors.New("no such key request")
	errKeyRequestDenied   = errors.New("key request denied")
	errKeyRequestTooMany  = errors.New("too many key requests")
)

// keyRequest is a tool's request for a key, or for more spaces for the key it
// has. It is in memory only, in the keyStore, and goes with it when the
// account closes.
type keyRequest struct {
	api.KeyRequest
	secretHash string
	// answer is the owner's; nil while the request waits for it.
	answer *api.KeyRequestAnswer
}

// liveRequests drops the requests whose time is up and returns the others.
// s.mu is held.
func (s *keyStore) liveRequests() []*keyRequest {
	now := keyTime()
	s.requests = slices.DeleteFunc(s.requests, func(r *keyRequest) bool { return !now.Before(r.ExpiresAt) })
	return s.requests
}

// waitingRequests lists the requests without an answer, oldest first.
func (s *keyStore) waitingRequests() []api.KeyRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting()
}

// waiting is waitingRequests with s.mu held.
func (s *keyStore) waiting() []api.KeyRequest {
	out := []api.KeyRequest{}
	for _, r := range s.liveRequests() {
		if r.answer == nil {
			out = append(out, r.KeyRequest)
		}
	}
	return out
}

// request adds what a tool asks for.
func (s *keyStore) request(req api.KeyRequest) (api.KeyRequestCreated, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.waiting()) >= maxKeyRequests {
		return api.KeyRequestCreated{}, errKeyRequestTooMany
	}
	secret := mintToken()
	req.Id, req.Code, req.CreatedAt = newKeyId(), rand.Text()[:6], keyTime()
	req.ExpiresAt = req.CreatedAt.Add(keyRequestTTL)
	s.requests = append(s.requests, &keyRequest{KeyRequest: req, secretHash: hashKey(secret)})
	return api.KeyRequestCreated{Id: req.Id, Secret: secret, Code: req.Code, ExpiresAt: req.ExpiresAt}, nil
}

// answerRequest records the owner's answer to a request that waits for one.
// The key gets it when the tool collects.
func (s *keyStore) answerRequest(id string, answer *api.KeyRequestAnswer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.liveRequests(), func(r *keyRequest) bool { return r.Id == id && r.answer == nil })
	if i < 0 {
		return errKeyRequestNotFound
	}
	s.requests[i].answer = answer
	return nil
}

// collectRequest gives the tool what the owner allowed, once: the text and
// the record of a new key, or the record alone of the key that got more
// spaces. The record is nil while the request waits. A failed save leaves the
// request to be collected again.
func (s *keyStore) collectRequest(ctx context.Context, id, secret string) (text string, rec *keyRecord, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := hashKey(secret)
	i := slices.IndexFunc(s.liveRequests(), func(r *keyRequest) bool { return r.Id == id && r.secretHash == hash })
	if i < 0 {
		return "", nil, errKeyRequestNotFound
	}
	r := s.requests[i]
	switch {
	case r.answer == nil:
		return "", nil, nil
	case r.answer.Decision == api.KeyRequestDeny:
		return "", nil, errKeyRequestDenied
	}
	var next keyRecord
	var old *apiToken
	if r.KeyId == "" {
		text, next = newKey(r.Name, r.App)
	} else {
		old = s.byId(r.KeyId) // revoke takes the key's requests with it
		next = old.key.record()
	}
	next.allow(r)
	if err := s.save(ctx, next, old); err != nil {
		return "", nil, err
	}
	s.requests = slices.Delete(s.requests, i, i+1)
	return text, &next, nil
}

// allow gives the key what the owner chose for a request, on top of what it
// has. It writes to clones: a call may be reading the record this one is from.
func (rec *keyRecord) allow(r *keyRequest) {
	rec.AllSpaces = cmp.Or(r.answer.AllSpaces, rec.AllSpaces)
	rec.Spaces = slices.Clone(rec.Spaces)
	for _, chosen := range r.answer.Spaces {
		if i := slices.IndexFunc(rec.Spaces, func(sp api.KeySpace) bool { return sp.SpaceId == chosen.SpaceId }); i >= 0 {
			rec.Spaces[i] = chosen.KeySpace
		} else {
			rec.Spaces = append(rec.Spaces, chosen.KeySpace)
		}
	}
	wanted := map[string][]string{}
	maps.Copy(wanted, rec.Wanted)
	for _, want := range r.Wanted {
		ids := slices.Clone(wanted[want.Bundle])
		for _, chosen := range r.answer.Spaces {
			if slices.Contains(chosen.Bundles, want.Bundle) && !slices.Contains(ids, chosen.SpaceId) {
				ids = append(ids, chosen.SpaceId)
			}
		}
		wanted[want.Bundle] = ids
	}
	rec.Wanted = wanted
}
