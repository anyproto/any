package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/server"
)

// `any auth ...` — authorize a server that started without an account.
// Maps 1:1 onto GET/POST /v1/auth.
func newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "authorize the running server (generate, restore or select an account)",
	}

	var (
		mnemonic      string
		mnemonicStdin bool
		account       string
		index         uint32
		replace       bool
	)
	login := &cobra.Command{
		Use:   "login",
		Short: "POST /v1/auth — generate a fresh account, restore one from a mnemonic, or select a local one (--replace switches a managed server)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if mnemonicStdin {
				if mnemonic != "" {
					return errors.New("--mnemonic and --mnemonic-stdin are mutually exclusive")
				}
				var err error
				if mnemonic, err = readLine(os.Stdin); err != nil {
					return fmt.Errorf("read mnemonic: %w", err)
				}
			}
			cl := newClient(flags.Timeout)
			req := api.AuthRequest{
				Mnemonic:  mnemonic,
				AccountId: account,
				Replace:   replace,
			}
			// Only an explicit --index goes on the wire — the server
			// applies the any default (1) to a restore without one, and
			// rejects index without mnemonic.
			if cmd.Flags().Changed("index") {
				req.Index = &index
			}
			resp, err := cl.Authorize(cmd.Context(), req)
			if err != nil {
				return err
			}
			// The generated phrase goes to stderr (backup warning),
			// keeping stdout machine-readable like `init`.
			if resp.Mnemonic != "" {
				if err := server.PrintMnemonic(cmd.ErrOrStderr(), resp.Mnemonic); err != nil {
					return fmt.Errorf("the account was created, but its recovery phrase could not be written: %w", err)
				}
				resp = &api.AuthResponse{AccountId: resp.AccountId, Created: resp.Created}
			}
			return printJSON(resp)
		},
	}
	login.Flags().StringVar(&mnemonic, "mnemonic", "", "restore from an existing BIP-39 phrase (prefer --mnemonic-stdin: flags leak into shell history)")
	login.Flags().BoolVar(&mnemonicStdin, "mnemonic-stdin", false, "read the BIP-39 phrase from stdin")
	login.Flags().StringVar(&account, "account", "", "select an account that already has a local wallet")
	login.Flags().Uint32Var(&index, "index", 1, "account derivation index for --mnemonic (1 = any default; 0 = anytype-derived accounts)")
	login.Flags().BoolVar(&replace, "replace", false, "switch a managed server to this account in place (tears the current one down; needs --control-token)")

	logout := &cobra.Command{
		Use:   "logout",
		Short: "DELETE /v1/auth — tear the account down in place; the managed server stays up unauthorized",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newClient(flags.Timeout).Deauthorize(cmd.Context())
		},
	}

	discard := &cobra.Command{
		Use:   "discard",
		Short: "DELETE /v1/auth/login — end a login that waits for its first sync and remove what it made on this device",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newClient(flags.Timeout).DiscardLogin(cmd.Context())
		},
	}

	status := &cobra.Command{
		Use:   "status",
		Short: "GET /v1/auth — authorization state + locally available accounts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := newClient(flags.Timeout)
			resp, err := cl.AuthStatus(cmd.Context())
			if err != nil {
				return err
			}
			return printJSON(resp)
		},
	}

	cmd.AddCommand(login, logout, discard, status, newAuthPairCmd())
	return cmd
}
