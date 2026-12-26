package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-store/v2/anyenc"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

// keysCollection holds the account's keys, in its sdk.db. No route can name
// it: the local store reaches "l_*" only, and an SDK read only what starts
// with the id of a space or of an object.
const keysCollection = "auth_keys"

// lastUsedInterval is how often the keys' last use is saved.
const lastUsedInterval = 5 * time.Minute

var errKeyNotFound = errors.New("no such key")

// keyRecord is a key as it is stored: what the API tells about it, the hash
// of its text, and when it ends, which no route sets.
type keyRecord struct {
	api.KeyInfo
	Hash      string     `json:"hash"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// Wanted has each bundle the tool asked a space for, and the ids of the
	// spaces the owner chose for it (key_requests.go).
	Wanted map[string][]string `json:"wanted,omitempty"`
}

// access is what the key may do in one of the account's spaces: read, write,
// or nothing.
func (rec *keyRecord) access(spaceId string) string {
	if i := slices.IndexFunc(rec.Spaces, func(sp api.KeySpace) bool { return sp.SpaceId == spaceId }); i >= 0 {
		return rec.Spaces[i].Access
	}
	if rec.FullAccess {
		return api.KeyAccessWrite
	}
	return rec.AllSpaces
}

// newKey returns the record of a new key, and its text, which is not kept.
func newKey(name, app string) (text string, rec keyRecord) {
	text = mintToken()
	return text, keyRecord{
		KeyInfo: api.KeyInfo{Id: newKeyId(), Name: name, App: app, CreatedAt: keyTime()},
		Hash:    hashKey(text),
	}
}

func newKeyId() string { return mintToken()[:16] }

// apiKey is the part of a token that a key has. Only lastUsed moves; any
// other change makes a new apiKey.
type apiKey struct {
	keyRecord
	lastUsed atomic.Pointer[time.Time]
	// techSpaceId is never a space of a key, "all spaces" included.
	techSpaceId string
	// end ends the token's session, and with it the key's open streams.
	end context.CancelFunc
}

// record returns the key with its last use.
func (k *apiKey) record() keyRecord {
	rec := k.keyRecord
	rec.LastUsedAt = k.lastUsed.Load()
	return rec
}

// allows reports whether the key opens a route with this space rule on the
// space. A nil key limits nothing.
func (k *apiKey) allows(spaceId string, rule accessRule) bool {
	if k == nil {
		return true
	}
	if spaceId == k.techSpaceId {
		return false
	}
	access := k.access(spaceId)
	return access == api.KeyAccessWrite || access == api.KeyAccessRead && rule == accessSpaceRead
}

// spaceInfo leaves out what a limited key does not see of a space: the push
// keys, the private settings, which anySpaceType is one of, and the id of a
// parent that is no space of the key.
func (k *apiKey) spaceInfo(info api.SpaceInfo) api.SpaceInfo {
	if k == nil {
		return info
	}
	info.Push, info.Settings, info.AnySpaceType = nil, nil, ""
	if !k.allows(info.ParentSpaceId, accessSpaceRead) {
		info.ParentSpaceId = ""
	}
	return info
}

// setsOwnApp reports whether the request sets the key's own app and nothing
// else. A null entry would uninstall the app.
func (k *apiKey) setsOwnApp(req *api.DeviceUpdateRequest) bool {
	return k.App != "" && req.Name == "" && len(req.Apps) == 1 && req.Apps[k.App] != nil
}

// keyStore holds the keys of the open account: the rows, and the copy in
// memory that checkToken goes by. It lives as long as the engine.
type keyStore struct {
	coll        anystore.Collection
	session     context.Context // the engine's
	techSpaceId string
	// byHash is the copy: keyRecord.Hash → *apiToken.
	byHash sync.Map
	// mu lets one change at a time write its row and then the copy. It
	// guards requests too.
	mu sync.Mutex
	// requests holds the tools' requests for a key (key_requests.go), oldest
	// first.
	requests []*keyRequest
}

// openKeys loads the keys kept in the account's database.
func openKeys(ctx context.Context, db anystore.DB, session context.Context, techSpaceId string) (*keyStore, error) {
	coll, err := db.Collection(ctx, keysCollection)
	if err != nil {
		return nil, err
	}
	s := &keyStore{coll: coll, session: session, techSpaceId: techSpaceId}
	rows, err := coll.Find(nil).Iter(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fa := getFastjsonArena()
	defer putFastjsonArena(fa)
	for rows.Next() {
		doc, err := rows.Doc()
		if err != nil {
			return nil, err
		}
		var rec keyRecord
		if err := json.Unmarshal(doc.Value().FastJson(fa).MarshalTo(nil), &rec); err != nil {
			return nil, err
		}
		fa.Reset()
		s.admit(rec, nil)
	}
	return s, rows.Err()
}

func hashKey(text string) string {
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:])
}

// admit puts a key into the copy. With old it takes over old's session, so
// the open streams go on; without, it starts one.
func (s *keyStore) admit(rec keyRecord, old *apiToken) {
	tok := &apiToken{key: &apiKey{keyRecord: rec, techSpaceId: s.techSpaceId}}
	tok.key.lastUsed.Store(rec.LastUsedAt)
	if old != nil {
		tok.session, tok.key.end = old.session, old.key.end
	} else {
		tok.session, tok.key.end = context.WithCancel(s.session)
	}
	s.byHash.Store(rec.Hash, tok)
}

// save writes a key's row and then admits it.
func (s *keyStore) save(ctx context.Context, rec keyRecord, old *apiToken) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	row, err := anyenc.ParseJson(string(raw))
	if err != nil {
		return err
	}
	if err := s.coll.UpsertOne(ctx, row); err != nil {
		return err
	}
	s.admit(rec, old)
	return nil
}

// open reports whether the account of the keys is open. When it begins to
// close, all its keys end at once, before the store goes.
func (s *keyStore) open() bool { return s != nil && s.session.Err() == nil }

// find returns the live key with this text and notes the use; nil when there
// is none, as in the nil store of a server without an open account.
func (s *keyStore) find(text string) *apiToken {
	if s == nil {
		return nil
	}
	v, ok := s.byHash.Load(hashKey(text))
	if !ok {
		return nil
	}
	tok, now := v.(*apiToken), keyTime()
	if end := tok.key.ExpiresAt; tok.session.Err() != nil || end != nil && !now.Before(*end) {
		return nil
	}
	tok.key.lastUsed.Store(&now)
	return tok
}

func keyTime() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// list returns the keys, oldest first.
func (s *keyStore) list() []*apiToken {
	var out []*apiToken
	s.byHash.Range(func(_, tok any) bool {
		out = append(out, tok.(*apiToken))
		return true
	})
	slices.SortFunc(out, func(a, b *apiToken) int {
		return cmp.Or(a.key.CreatedAt.Compare(b.key.CreatedAt), cmp.Compare(a.key.Id, b.key.Id))
	})
	return out
}

// byId returns the key with this id, nil when there is none.
func (s *keyStore) byId(id string) *apiToken {
	for _, tok := range s.list() {
		if tok.key.Id == id {
			return tok
		}
	}
	return nil
}

// create makes a key and returns its text, which is not kept.
func (s *keyStore) create(ctx context.Context, name, app string, access api.KeyAccess) (api.KeyCreateResponse, error) {
	text, rec := newKey(name, app)
	rec.KeyAccess = access
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.save(ctx, rec, nil); err != nil {
		return api.KeyCreateResponse{}, err
	}
	return api.KeyCreateResponse{Key: text, KeyInfo: rec.KeyInfo}, nil
}

// replace gives a key another name and other access, and ends its open
// streams: a client that still may opens them again. What a space was chosen
// for is forgotten with the space.
func (s *keyStore) replace(ctx context.Context, id, name string, access api.KeyAccess) (api.KeyInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.byId(id)
	if old == nil {
		return api.KeyInfo{}, errKeyNotFound
	}
	rec := old.key.record()
	rec.Name, rec.KeyAccess = name, access
	rec.Wanted = maps.Clone(rec.Wanted)
	for bundle, ids := range rec.Wanted {
		rec.Wanted[bundle] = slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
			return !slices.ContainsFunc(access.Spaces, func(sp api.KeySpace) bool { return sp.SpaceId == id })
		})
	}
	if err := s.save(ctx, rec, nil); err != nil {
		return api.KeyInfo{}, err
	}
	old.key.end()
	return rec.KeyInfo, nil
}

// addSpace gives a key a space it has created, to read and to write. The key
// may be gone by now, or have the space already.
func (s *keyStore) addSpace(ctx context.Context, id, spaceId string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.byId(id)
	if old == nil || old.limits().allows(spaceId, accessSpaceWrite) {
		return nil
	}
	rec := old.key.record()
	rec.Spaces = append(slices.Clone(rec.Spaces), api.KeySpace{SpaceId: spaceId, Access: api.KeyAccessWrite})
	return s.save(ctx, rec, old)
}

// revoke removes a key and ends its open streams and its requests.
func (s *keyStore) revoke(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.byId(id)
	if old == nil {
		return errKeyNotFound
	}
	if err := s.coll.DeleteId(ctx, id); err != nil {
		return err
	}
	s.byHash.Delete(old.key.Hash)
	old.key.end()
	s.requests = slices.DeleteFunc(s.requests, func(r *keyRequest) bool { return r.KeyId == id })
	return nil
}

// saveLastUsed writes the keys used since the last time.
func (s *keyStore) saveLastUsed(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tok := range s.list() {
		rec := tok.key.record()
		if rec.LastUsedAt == tok.key.LastUsedAt {
			continue
		}
		if err := s.save(ctx, rec, tok); err != nil {
			authLog.Warn("last use of a key not saved", zap.String("key", rec.Id), zap.Error(err))
		}
	}
}

// keepLastUsed calls saveLastUsed every few minutes and when the account
// closes. An engine goroutine: teardown joins it before it closes the SDK.
func (s *keyStore) keepLastUsed(ctx context.Context) {
	tick := time.NewTicker(lastUsedInterval)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			s.saveLastUsed(ctx)
		case <-ctx.Done():
			s.saveLastUsed(context.WithoutCancel(ctx))
			return
		}
	}
}
