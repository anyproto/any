package api

import "encoding/json"

// Search modes. Hybrid runs both content legs and fuses them by
// reciprocal rank; fts / vector run one leg only. Hybrid and fts lead
// with the title pass — the objects whose name matches the typed words
// — and title runs that pass alone (docs/13-index.md § Search).
const (
	SearchModeHybrid = "hybrid"
	SearchModeFTS    = "fts"
	SearchModeVector = "vector"
	SearchModeTitle  = "title"
)

// SearchMatch values: the tier a title hit came from, in the order the
// reply lists them. A content hit carries none.
const (
	// SearchMatchExact: the name is the typed words.
	SearchMatchExact = "exact"
	// SearchMatchPrefix: the name starts with the typed words; the last
	// one is completed unless the query ends in whitespace.
	SearchMatchPrefix = "prefix"
	// SearchMatchPhrase: the typed words appear in order inside the name.
	SearchMatchPhrase = "phrase"
	// SearchMatchWords: every typed word is in the name, in any order.
	SearchMatchWords = "words"
)

// SearchRequest is the body of POST /v1/spaces/:spaceId/search. The
// search runs over the server's local index (see docs/13-index.md).
type SearchRequest struct {
	// Query is the search text. Required.
	Query string `json:"query"`
	// Scopes restricts results to the given index scopes (basic, chat,
	// props, …). Empty = all scopes.
	Scopes []string `json:"scopes,omitempty"`
	// Limit caps returned records — every hit is a distinct
	// (objectId, dataset, recordId); title hits count. Default 10,
	// max 100.
	Limit int `json:"limit,omitempty"`
	// Mode is hybrid (default), fts, vector or title. Vector requires an
	// embedder configured on the server. Title lists the objects whose
	// name matches the typed words, one hit per object, and takes no
	// Scopes or Passages.
	Mode string `json:"mode,omitempty"`
	// Require / Exclude are extra must / must-not terms ($require /
	// $exclude) — a hit must contain every Require term and no Exclude
	// term, in every mode: the FTS leg matches on them, and vector hits
	// are post-filtered against the FTS index before fusion. Each term
	// may be a "phrase", prefix*, "phrase pre"* or ^anchored clause. A
	// title hit is bound against its name alone.
	Require []string `json:"require,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
	// MaxData bounds each hit's Data to a window of at most this many
	// runes around the first query/require term match (the head when
	// nothing matches). 0 = DefaultSearchMaxData; -1 = the whole indexed
	// chunk text. DataOffset / DataTotal on the hit locate the window.
	MaxData int `json:"maxData,omitempty"`
	// Passages asks for up to this many further matching chunks per
	// record, best first, on hit.passages (0 = none, max 10). They are
	// the record's other chunks that ranked within the search window,
	// not every chunk of the record.
	Passages int `json:"passages,omitempty"`
	// Filter keeps only hits whose host object matches this condition,
	// in the /objects/query filter grammar verbatim (any.type,
	// any.collections, <ownerId>.<propId>, modifiedAt, …), in every mode — like Require /
	// Exclude. The object's live row is checked, so a property write is
	// honored at once. Limit still counts matching records. An object
	// with no row never matches. null and {} mean no filter.
	Filter json.RawMessage `json:"filter,omitempty"`
}

// MaxSearchPassages caps SearchRequest.Passages.
const MaxSearchPassages = 10

// DefaultSearchMaxData is the Data window applied when a request leaves
// MaxData unset: enough for a one-line preview or an agent to judge the
// match, and a bounded reply whatever the record size — the full record
// stays one dataset query away.
const DefaultSearchMaxData = 512

// SearchHit is one ranked result — the indexed record's identity plus
// its indexed text. Score semantics depend on the effective mode: BM25
// for fts, cosine similarity for vector, and for hybrid the RRF sum
// divided by its maximum (0–1 whatever the leg weights, comparable
// across responses); a title hit carries BM25 whatever the mode. Within
// one block of one response higher is better, and the order across
// blocks is authoritative.
type SearchHit struct {
	Scope    string `json:"scope"`
	ObjectId string `json:"objectId"`
	Dataset  string `json:"dataset"`
	RecordId string `json:"recordId"`
	// Data is the hit's indexed text, windowed to MaxData runes around
	// the first matching term. DataOffset is the window's rune offset
	// into the chunk's full indexed text and DataTotal that text's rune
	// length — Data is the whole text iff DataOffset == 0 and
	// len([]rune(Data)) == DataTotal.
	Data string `json:"data"`
	// Match marks a title hit — the object's name matched the typed
	// words — with its tier (SearchMatch*). Title hits lead the reply in
	// tier order and never carry Passages; a content hit has no Match.
	// Scores compare only within the title block or within the content
	// block; the order is authoritative.
	Match string `json:"match,omitempty"`
	// Passages are the record's next best matching chunks. Absent when
	// the request did not ask (SearchRequest.Passages) and when the
	// record has no other matching chunk in the search window.
	Passages []SearchPassage `json:"passages,omitempty"`
	// Chunk is the 0-based chunk of the record this hit shows: long
	// records are indexed as several docs, and the hit is the record's
	// best-ranked one. One hit per record — no client-side dedupe.
	Chunk      int     `json:"chunk,omitempty"`
	DataOffset int     `json:"dataOffset,omitempty"`
	DataTotal  int     `json:"dataTotal"`
	Score      float64 `json:"score"`
}

// SearchPassage is one further matching chunk of a hit's record, with
// the same Data window fields as the hit.
type SearchPassage struct {
	Data       string  `json:"data"`
	Chunk      int     `json:"chunk,omitempty"`
	DataOffset int     `json:"dataOffset,omitempty"`
	DataTotal  int     `json:"dataTotal"`
	Score      float64 `json:"score"`
}

// VectorStatus values — the search response tells the consumer (often
// an agent deciding how much to trust recall) what happened to the
// vector leg, not just that it silently fell back to lexical search.
const (
	// VectorStatusUsed: the vector leg ran and took part in the ranking.
	VectorStatusUsed = "used"
	// VectorStatusUnavailable: an embedder is configured but did not
	// answer for this query — unreachable or not within the query budget
	// (a retry may differ), or at a dimension the index does not hold
	// (the model changed). Hybrid degraded to FTS;
	// mode=vector would have returned 503.
	VectorStatusUnavailable = "unavailable"
	// VectorStatusDisabled: no embedder is configured on this server —
	// vector search can never run until config changes.
	VectorStatusDisabled = "disabled"
	// VectorStatusSkipped: vector was not attempted although available
	// on this server — the caller asked for mode=fts or mode=title, the
	// Filter matched no object so no leg ran, or the title pass filled
	// the page so no content leg ran.
	VectorStatusSkipped = "skipped"
)

// SearchResponse is the reply. Mode reports the mode that actually ran:
// a hybrid request degrades to "fts" when no embedder is configured or
// the query embedding failed — VectorStatus says which of those it was.
type SearchResponse struct {
	Hits []SearchHit `json:"hits"`
	Mode string      `json:"mode"`
	// VectorStatus: used | unavailable | disabled | skipped — whether
	// semantic recall participated in this response and, if not, why.
	VectorStatus string `json:"vectorStatus"`
	// Truncated is set when a leg's read budget under Filter ended and
	// the page holds fewer than Limit records: the index may hold
	// matches the reply cannot show. Absent without a filter. A Filter
	// no object satisfies answers empty without running a leg
	// (VectorStatus then reads skipped, or disabled without an embedder).
	Truncated bool `json:"truncated,omitempty"`
	// ScoreScale names the scale of the content hits' scores: "unit" in
	// hybrid mode (0–1, comparable across responses). Absent otherwise:
	// BM25 and cosine compare only within one response.
	ScoreScale string `json:"scoreScale,omitempty"`
}

// ScoreScaleUnit marks hybrid content scores: the RRF sum over its maximum.
const ScoreScaleUnit = "unit"
