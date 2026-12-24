package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/server"
)

// globalFlags is the flat bag of flags shared across subcommands.
// CLI-only: Addr and Timeout. Server-facing: ConfigPath, DataDir,
// Addr (reused as bind addr in `run`), WalletPath, LogLevel.
type globalFlags struct {
	// CLI client
	Addr    string
	Timeout time.Duration
	Verbose bool
	// ControlToken is the managed-mode control token (--control-token
	// / ANY_CONTROL_TOKEN), sent on every request; a standalone server
	// ignores it.
	ControlToken string
	// APIToken is the Bearer token (--api-token / ANY_TOKEN), sent on every
	// request; without one the CLI reads a standalone server's own token.
	APIToken string

	// Server (used by `run` and `init`)
	ConfigPath   string
	DataDir      string
	Mode         string
	Account      string
	WalletPath   string
	LogLevel     string
	PasskeyStdin bool
}

var flags globalFlags

// topLevelName is the name of cmd's top-level subcommand (`auth` for
// `any auth login`).
func topLevelName(cmd *cobra.Command) string {
	for cmd.HasParent() && cmd.Parent().HasParent() {
		cmd = cmd.Parent()
	}
	return cmd.Name()
}

// discoverAddr returns the bound address of the one server serving the
// data dir's account (config file / ANY_DATA_DIR / ANY_ACCOUNT), or ""
// when there is none, several, or the address is unknown — the caller
// then falls back to the default. Every failure is silent: discovery
// is a convenience, not a gate.
func discoverAddr() string {
	cfg, err := config.LoadClient(config.Flags{})
	if err != nil {
		return ""
	}
	running, err := server.FindRunning(config.ExpandTilde(cfg.DataDir), cfg.Account)
	if err != nil || len(running) != 1 {
		return ""
	}
	return running[0].Addr
}

// newClient builds the HTTP client for a CLI call from the global
// flags. Every command goes through here so the tokens ride
// each request; timeout 0 disables the request deadline (streams,
// uploads, downloads).
func newClient(timeout time.Duration) *client.Client {
	addr := cmp.Or(flags.Addr, api.DefaultListenAddr)
	return client.New(addr, timeout).WithControlToken(controlToken()).WithToken(bearerToken(addr))
}

// tokenFile is the file the command's token is from, "" when the user named
// the token or there is none.
var tokenFile string

// bearerToken resolves the token for the server at addr: the flag, the
// environment, else the file the server left in the data dir. Like
// controlToken it is no flag default, so `--help` never shows it.
func bearerToken(addr string) string {
	tokenFile = ""
	if token := cmp.Or(flags.APIToken, os.Getenv("ANY_TOKEN")); token != "" {
		return token
	}
	cfg, err := config.LoadClient(config.Flags{})
	if err != nil {
		return ""
	}
	var token string
	token, tokenFile = server.ReadServerToken(config.ExpandTilde(cfg.DataDir), addr)
	return token
}

// nameTokenFile says where a refused token is from when the user did not name
// it: a server that was killed leaves its file.
func nameTokenFile(err error) error {
	var refused *client.ServerError
	if tokenFile != "" && errors.As(err, &refused) && refused.API.Code == "token.invalid" {
		return fmt.Errorf("%w (the token is from %s, which may be left from a server that is gone: delete the file, or name another token with ANY_TOKEN)", err, tokenFile)
	}
	return err
}

// controlToken resolves the managed-mode control token: the flag, else
// the environment. Read here rather than as the flag's default so the
// token never appears in `--help` output.
func controlToken() string {
	if flags.ControlToken != "" {
		return flags.ControlToken
	}
	return os.Getenv("ANY_CONTROL_TOKEN")
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "any",
		Short: "any — all-in-one binary wrapping any-sync-sdk over HTTP",
		Long: `any is a single binary that provides an HTTP/JSON server over
the any-sync-sdk plus a CLI client. Run 'any run' to start the server,
then every 'any <cmd>' that works on its data makes HTTP calls to it.
'any init' and 'any debug neural-engine' need no server, and on Unix
'any stop' signals the server that holds the account's lock, without HTTP.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		// Without --addr a client command reaches the server serving the data
		// dir's account at its recorded server.addr, an ephemeral port included.
		// `run` binds the flag; `init`, `stop` and `debug neural-engine` never connect.
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			if flags.Addr != "" {
				return
			}
			switch topLevelName(cmd) {
			case "run", "init", "stop":
				return
			case "debug":
				if cmd.Name() == "neural-engine" {
					return
				}
			}
			if addr := discoverAddr(); addr != "" {
				flags.Addr = addr
			}
		},
	}

	root.PersistentFlags().StringVar(&flags.Addr, "addr", "", "server address (bind addr for `run`, connect addr otherwise)")
	root.PersistentFlags().DurationVar(&flags.Timeout, "timeout", 30*time.Second, "request timeout for CLI calls")
	root.PersistentFlags().BoolVar(&flags.Verbose, "verbose", false, "log HTTP request/response to stderr")
	root.PersistentFlags().StringVar(&flags.ControlToken, "control-token", "", "managed-mode control token; prefer ANY_CONTROL_TOKEN (a flag value is visible in the process list). Gates auth, shutdown, local-discovery, account deletion, token creation, keys and requests for them on a managed server")

	// Not --token: `join` and `push token set` have a flag of that name.
	root.PersistentFlags().StringVar(&flags.APIToken, "api-token", "", "token for the server; prefer ANY_TOKEN (a flag value is visible in the process list). Without one, a standalone server's own token is read from the data dir")

	root.AddCommand(
		newRunCmd(),
		newInitCmd(),
		newAuthCmd(),
		newTokenCmd(),
		newKeyCmd(),
		newStatusCmd(),
		newStopCmd(),
		newQuerySubscribeCmd(),
		newAggregateCmd(),
		newUpsertCmd(),
		newTypeCmd(),
		newCollectionCmd(),
		newObjectCmd(),
		newBundleCmd(),
		newCatalogCmd(),
		newChatCmd(),
		newEditorCmd(),
		newFileCmd(),
		newAccountCmd(),
		newIdentitiesCmd(),
		newDevicesCmd(),
		newLocalCmd(),
		newSpaceCmd(),
		newChildCmd(),
		newDatasetsCmd(),
		newSearchCmd(),
		newBacklinksCmd(),
		newLinksCmd(),
		newMembersCmd(),
		newInviteCmd(),
		newJoinCmd(),
		newOneToOneCmd(),
		newACLCmd(),
		newDebugCmd(),
		newLocalDiscoveryCmd(),
		newSyncStatusCmd(),
		newReadStateCmd(),
		newEventsCmd(),
		newProcessCmd(),
		newPushCmd(),
		newVersionCmd(),
	)
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	root := newRootCmd()
	err := root.Execute()
	if err == nil {
		return 0
	}
	fmt.Fprintln(os.Stderr, "any:", nameTokenFile(err))
	return exitCode(err)
}
