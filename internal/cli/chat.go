package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
)

// newChatCmd is the root for `any chat <subcommand>`. The subcommands
// line up 1:1 with the chat write endpoints under
// /v1/spaces/:id/objects/:objectId/chat.
//
// For tailing live messages use `any query-subscribe SPACE OBJ
// --dataset chat_messages` — the chat endpoints intentionally don't
// expose a chat-specific subscribe.
func newChatCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "send / edit / delete / react to messages and mark them read on a chat object (reads via `any query`)",
	}
	cmd.AddCommand(
		newChatSendCmd(),
		newChatEditCmd(),
		newChatDeleteCmd(),
		newChatReactCmd(),
		newChatReadCmd(),
		newChatReadAllCmd(),
		newChatReactionsReadCmd(),
	)
	return cmd
}

func newChatSendCmd() *cobra.Command {
	var (
		text           string
		file           string
		replyTo        string
		agentName      string
		agentDebugLink string
		agentDone      bool
		agentReact     bool
	)
	cmd := &cobra.Command{
		Use:   "send <spaceId> <objectId>",
		Short: "POST a new message",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readTextInput(text, file)
			if err != nil {
				return err
			}
			var agent *api.ChatAgentMeta
			if agentName != "" {
				agent = &api.ChatAgentMeta{Name: agentName, DebugLink: agentDebugLink, Done: agentDone, React: agentReact}
			} else if agentDebugLink != "" || cmd.Flags().Changed("agent-done") || agentReact {
				return fmt.Errorf("--agent-debug-link / --agent-done / --agent-react require --agent-name")
			}
			cl := newClient(flags.Timeout)
			out, err := cl.ChatSend(cmd.Context(), args[0], args[1], api.ChatSendRequest{
				Text:             body,
				ReplyToMessageId: replyTo,
				Agent:            agent,
			})
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
	cmd.Flags().StringVar(&text, "text", "", "message text (markdown). Mutually exclusive with --file")
	cmd.Flags().StringVar(&file, "file", "", "read message text from FILE (use - for stdin)")
	cmd.Flags().StringVar(&replyTo, "reply-to", "", "id of a message this reply targets")
	cmd.Flags().StringVar(&agentName, "agent-name", "", "mark this message as agent-authored under this display name")
	cmd.Flags().StringVar(&agentDebugLink, "agent-debug-link", "", "debug drill-down link (any://spaceId/objectId#turn_N); requires --agent-name")
	cmd.Flags().BoolVar(&agentDone, "agent-done", true, "agent run liveness: false while the run is still going; requires --agent-name")
	cmd.Flags().BoolVar(&agentReact, "agent-react", false, "ask the agent serving the chat to start a run on this message; requires --agent-name")
	return cmd
}

func newChatEditCmd() *cobra.Command {
	var (
		text string
		file string
	)
	cmd := &cobra.Command{
		Use:   "edit <spaceId> <objectId> <msgId>",
		Short: "PATCH the text of one of your own messages",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readTextInput(text, file)
			if err != nil {
				return err
			}
			cl := newClient(flags.Timeout)
			out, err := cl.ChatEdit(cmd.Context(), args[0], args[1], args[2], api.ChatEditRequest{Text: &body})
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
	cmd.Flags().StringVar(&text, "text", "", "new message text (markdown). Mutually exclusive with --file")
	cmd.Flags().StringVar(&file, "file", "", "read new text from FILE (use - for stdin)")
	return cmd
}

func newChatDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <spaceId> <objectId> <msgId>",
		Short: "DELETE one of your own messages",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := newClient(flags.Timeout)
			out, err := cl.ChatDelete(cmd.Context(), args[0], args[1], args[2])
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
}

func newChatReactCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "react <spaceId> <objectId> <msgId> <emoji>",
		Short: "toggle your reaction (add if absent, remove if present)",
		Args:  cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := newClient(flags.Timeout)
			out, err := cl.ChatReact(cmd.Context(), args[0], args[1], args[2], args[3])
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
}

func newChatReadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "read <spaceId> <objectId> <msgId>",
		Short: "mark a message and everything ordered before it read",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newClient(flags.Timeout).ChatRead(cmd.Context(), args[0], args[1], args[2])
		},
	}
}

func newChatReadAllCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "read-all <spaceId> <objectId>",
		Short: "mark every message, mention and reaction in the chat read",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newClient(flags.Timeout).ChatReadAll(cmd.Context(), args[0], args[1])
		},
	}
}

func newChatReactionsReadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reactions-read <spaceId> <objectId> <msgId>",
		Short: "mark a message's unread reactions read",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newClient(flags.Timeout).ChatReactionsRead(cmd.Context(), args[0], args[1], args[2])
		},
	}
}

// readTextInput resolves the (--text, --file) pair into the message
// body. Exactly one must be supplied. --file - reads stdin so callers
// can pipe markdown in from $(cat file.md) or a heredoc.
func readTextInput(text, file string) (string, error) {
	switch {
	case text != "" && file != "":
		return "", fmt.Errorf("--text and --file are mutually exclusive")
	case text != "":
		return text, nil
	case file == "-":
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		return string(buf), nil
	case file != "":
		buf, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", file, err)
		}
		return string(buf), nil
	default:
		return "", fmt.Errorf("supply --text TEXT or --file PATH (use - for stdin)")
	}
}

// printJSON pretty-prints v to stdout. House style matches `any
// status`, `any chat list`, etc. — one big indented JSON block. A
// failed write is the command's error: the caller did not get its output.
func printJSON(v any) error {
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(buf))
	return err
}
