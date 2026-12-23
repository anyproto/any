package cli

import (
	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
)

// `any token create <name>` — POST /v1/tokens: a full-access token for an
// app, printed once.
func newTokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "tokens of the running server's callers",
	}
	req := api.TokenRequest{}
	create := &cobra.Command{
		Use:   "create <name>",
		Short: "POST /v1/tokens — create a full-access token for an app; it ends when the server stops",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			out, err := newClient(flags.Timeout).CreateToken(cmd.Context(), req)
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
	create.Flags().BoolVar(&req.TiedToAccount, "tied-to-account", false, "end the token on logout and account switch too; needs an open account")
	cmd.AddCommand(create)
	return cmd
}
