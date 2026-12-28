package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
)

// `any key ...` — the lasting keys of outside tools (docs/32-local-auth.md).
func newKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "key",
		Short: "lasting keys for outside tools, each limited to the spaces you choose",
	}
	cmd.AddCommand(newKeyCreateCmd(), newKeyListCmd(), newKeyChangeCmd(), newKeyRevokeCmd(),
		newKeyRequestsCmd(), newKeyApproveCmd(), newKeyDenyCmd())
	return cmd
}

// keyAccessFlags adds the flags that say what a key opens.
func keyAccessFlags(cmd *cobra.Command, access *api.KeyAccess) {
	cmd.Flags().Func("space", "a space the key opens: <spaceId>=read or <spaceId>=write (repeatable)", func(spec string) error {
		sp, err := parseKeySpace(spec)
		access.Spaces = append(access.Spaces, sp)
		return err
	})
	cmd.Flags().StringVar(&access.AllSpaces, "all-spaces", "", "read or write: open every space, the ones to come too")
	cmd.Flags().BoolVar(&access.FullAccess, "full-access", false, "open all that an app token opens")
}

// parseKeySpace reads <spaceId>=read or <spaceId>=write.
func parseKeySpace(spec string) (api.KeySpace, error) {
	id, level, _ := strings.Cut(spec, "=")
	if level != api.KeyAccessRead && level != api.KeyAccessWrite {
		return api.KeySpace{}, fmt.Errorf("say what is allowed there, %s=read or %s=write", id, id)
	}
	return api.KeySpace{SpaceId: id, Access: level}, nil
}

func newKeyCreateCmd() *cobra.Command {
	var req api.KeyCreateRequest
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "POST /v1/keys — create a key; it is printed once and lasts until revoked",
		Long: "Create a key for a tool. It is printed once and lasts until it is revoked.\n" +
			"It opens the spaces of the flags and those it creates itself.",
		Args: cobra.ExactArgs(1),
	}
	keyAccessFlags(cmd, &req.KeyAccess)
	cmd.Flags().StringVar(&req.App, "app", "", "slug of the tool, such as any-agents; it never changes")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		req.Name = args[0]
		out, err := newClient(flags.Timeout).KeyCreate(cmd.Context(), req)
		if err != nil {
			return err
		}
		return printJSON(out)
	}
	return cmd
}

func newKeyListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "GET /v1/keys — list the account's keys",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := newClient(flags.Timeout).Keys(cmd.Context())
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
}

func newKeyChangeCmd() *cobra.Command {
	var req api.KeyChangeRequest
	cmd := &cobra.Command{
		Use:   "change <id> <name>",
		Short: "PUT /v1/keys/:id — replace the key's name and all it opens",
		Args:  cobra.ExactArgs(2),
	}
	keyAccessFlags(cmd, &req.KeyAccess)
	// Without one the key would lose every space.
	cmd.MarkFlagsOneRequired("space", "all-spaces", "full-access")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		req.Name = args[1]
		out, err := newClient(flags.Timeout).KeyChange(cmd.Context(), args[0], req)
		if err != nil {
			return err
		}
		return printJSON(out)
	}
	return cmd
}

func newKeyRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "DELETE /v1/keys/:id — end a key at once",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return newClient(flags.Timeout).KeyRevoke(cmd.Context(), args[0])
		},
	}
}
