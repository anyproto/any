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

// keyAccessFlags adds the flags that say what a key opens and returns their
// reader.
func keyAccessFlags(cmd *cobra.Command) func() (api.KeyAccess, error) {
	var access api.KeyAccess
	var spaces []string
	cmd.Flags().StringArrayVar(&spaces, "space", nil, "a space the key opens: <spaceId>=read or <spaceId>=write (repeatable)")
	cmd.Flags().StringVar(&access.AllSpaces, "all-spaces", "", "read or write: open every space, the ones to come too")
	cmd.Flags().BoolVar(&access.FullAccess, "full-access", false, "open all that an app token opens")
	return func() (api.KeyAccess, error) {
		for _, spec := range spaces {
			id, level, ok := strings.Cut(spec, "=")
			if !ok {
				return access, fmt.Errorf("--space %s: say what the key may do there, %s=read or %s=write", spec, id, id)
			}
			access.Spaces = append(access.Spaces, api.KeySpace{SpaceId: id, Access: level})
		}
		return access, nil
	}
}

func newKeyCreateCmd() *cobra.Command {
	var app string
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "POST /v1/keys — create a key; it is printed once and lasts until revoked",
		Long: "Create a key for a tool. It is printed once and lasts until it is revoked.\n" +
			"It opens the spaces of the flags and those it creates itself.",
		Args: cobra.ExactArgs(1),
	}
	access := keyAccessFlags(cmd)
	cmd.Flags().StringVar(&app, "app", "", "slug of the tool, such as any-agents; it never changes")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		opens, err := access()
		if err != nil {
			return err
		}
		out, err := newClient(flags.Timeout).KeyCreate(cmd.Context(), api.KeyCreateRequest{Name: args[0], App: app, KeyAccess: opens})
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
	cmd := &cobra.Command{
		Use:   "change <id> <name>",
		Short: "PUT /v1/keys/:id — replace the key's name and all it opens",
		Args:  cobra.ExactArgs(2),
	}
	access := keyAccessFlags(cmd)
	// Without one the key would lose every space, which is what revoke is for.
	cmd.MarkFlagsOneRequired("space", "all-spaces", "full-access")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		opens, err := access()
		if err != nil {
			return err
		}
		out, err := newClient(flags.Timeout).KeyChange(cmd.Context(), args[0], api.KeyChangeRequest{Name: args[1], KeyAccess: opens})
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
