// Package page registers the built-in `page` type: the plain document.
//
// Hidden, no properties, two parts. `body` names the editor module's
// canonical collection, so an object of type `page` holds
// `editor_blocks` (docs/03-api.md § Parts and modules); `discussion`
// names the chat module's, so every page carries its own transcript.
// Every object has exactly one type; `page` is the answer for a plain
// document, and a client's own document type whose editor part names
// no other key addresses the same collection. Nothing stamps it: a
// client decides the type of each object it creates.
//
// Registered, not a bundle: the id is reserved and the declaration
// static, so every space has it by construction and no install can
// fork. The price is the registered-type freeze — no properties, no
// weight, no layout; a client that needs those declares a user type.
package page

import (
	"github.com/anyproto/any-sync-sdk/handler"

	"github.com/anyproto/any/internal/chat"
	"github.com/anyproto/any/internal/editor"
)

const (
	// TypeId is reserved — content-addressable user type ids never
	// produce it, and the xKey guard refuses user types claiming it.
	TypeId      = "page"
	Name        = "Page"
	Description = "A document: one body in the editor's canonical collection"

	// PartBody is the document; its dataset is the editor's canonical
	// collection.
	PartBody = "body"
	// PartDiscussion is the page's own chat; its dataset is the chat
	// module's canonical collection.
	PartDiscussion = "discussion"
)

// NewType returns the handler.Type to add to config.Config.Types (see
// internal/server/sdk.go). The SDK compiles the static parts into
// ownership of the editor's and the chat's canonical collections on
// every space: the write gate, discovery (`owners` of `editor_blocks`
// and `chat_messages`) and the parts read follow from the declaration.
func NewType() handler.Type {
	return handler.Type{
		Id:          TypeId,
		Name:        Name,
		Description: Description,
		Hidden:      true,
		Parts: []handler.Part{{
			Key:      PartBody,
			Name:     "Body",
			UI:       map[string]any{"type": "document"},
			Datasets: []handler.PartDataset{{Module: editor.Module}},
		}, {
			Key:      PartDiscussion,
			Name:     "Discussion",
			UI:       map[string]any{"type": "chat"},
			Datasets: []handler.PartDataset{{Module: chat.Module}},
		}},
	}
}
