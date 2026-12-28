package indexer

import (
	"context"
	"errors"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-store/v2/query"
)

// passedOverCollection holds one row per object the advance passed over
// ({id: spaceId:objectId}): the cursor is past changes of the object
// that the index never read.
const passedOverCollection = "passedOver"

// PassedOver returns the objects of spaceId the advance passed over.
func (s *Store) PassedOver(ctx context.Context, spaceId string) (map[string]struct{}, error) {
	coll, err := s.db.Collection(ctx, passedOverCollection)
	if err != nil {
		return nil, err
	}
	prefix := spaceId + ":"
	iter, err := coll.Find(query.And{
		query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, prefix)},
		query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, prefixUpper(prefix))},
	}).Iter(ctx)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	out := map[string]struct{}{}
	for iter.Next() {
		doc, err := iter.Doc()
		if err != nil {
			return nil, err
		}
		out[string(doc.Value().GetStringBytes("id"))[len(prefix):]] = struct{}{}
	}
	return out, iter.Err()
}

// SetPassedOver records the objects of spaceId in add as passed over
// and forgets those in drop, in one transaction.
func (s *Store) SetPassedOver(ctx context.Context, spaceId string, add, drop []string) error {
	if len(add) == 0 && len(drop) == 0 {
		return nil
	}
	coll, err := s.db.Collection(ctx, passedOverCollection)
	if err != nil {
		return err
	}
	tx, err := coll.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck — no-op after Commit
	a := &anyenc.Arena{}
	for _, objectId := range add {
		a.Reset()
		doc := a.NewObject()
		doc.Set("id", a.NewString(spaceId+":"+objectId))
		if err := coll.UpsertOne(tx.Context(), doc); err != nil {
			return err
		}
	}
	for _, objectId := range drop {
		if err := coll.DeleteId(tx.Context(), spaceId+":"+objectId); err != nil && !errors.Is(err, anystore.ErrDocNotFound) {
			return err
		}
	}
	return tx.Commit()
}
