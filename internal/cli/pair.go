package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/qr"
)

const pairCancelTimeout = 3 * time.Second

type authPairOpts struct {
	deviceName string
	scan       bool
	replace    bool
	yes        bool
	noQR       bool
}

type devicePairOpts struct {
	display bool
	scan    bool
	yes     bool
	noQR    bool
}

func newAuthPairCmd() *cobra.Command {
	var opts authPairOpts
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "pair this server into an existing account over a relay-only tunnel",
		Long: "Pair an unauthorized server into an existing account using a 6-digit\n" +
			"verification code. By default this device displays a QR code and ANYPAIR1\n" +
			"token on stderr; pass --scan to read a holder's token from stdin.\n" +
			"Tokens are never accepted as positional arguments.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runAuthPair(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&opts.scan, "scan", false, "read the holder's ANYPAIR1 pairing token from stdin instead of displaying one")
	cmd.Flags().StringVar(&opts.deviceName, "device-name", "", "display name shown to the holder and seeded into the device registry")
	cmd.Flags().BoolVar(&opts.replace, "replace", false, "on a managed server, pass replace:true to POST /v1/auth after claiming the key")
	cmd.Flags().BoolVar(&opts.yes, "yes", false, "accept the offered account without prompting")
	cmd.Flags().BoolVar(&opts.noQR, "no-qr", false, "suppress terminal QR code output in display mode")
	return cmd
}

func newDevicesPairCmd() *cobra.Command {
	var opts devicePairOpts
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "pair a new device into this running account over a relay-only tunnel",
		Long: "Pair a new device into the currently authorized account using a 6-digit\n" +
			"verification code. By default this command reads the joining device's\n" +
			"ANYPAIR1 token from stdin; pass --display to show a QR code and token on\n" +
			"stderr instead. Tokens are never accepted as positional arguments.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDevicePair(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&opts.display, "display", false, "display a QR code and ANYPAIR1 token instead of scanning one from stdin")
	cmd.Flags().BoolVar(&opts.scan, "scan", false, "read the joining device's ANYPAIR1 token from stdin (default)")
	cmd.Flags().BoolVar(&opts.yes, "yes", false, "approve the connected joining device without prompting")
	cmd.Flags().BoolVar(&opts.noQR, "no-qr", false, "suppress terminal QR code output in --display mode")
	return cmd
}

func runAuthPair(cmd *cobra.Command, opts authPairOpts) error {
	ctx := cmd.Context()
	stderr := cmd.ErrOrStderr()
	stdin := bufio.NewReader(cmd.InOrStdin())
	cl := newClient(flags.Timeout)
	streamCl := newClient(0)

	authStatus, err := cl.AuthStatus(ctx)
	if err != nil {
		return err
	}
	managed := authStatus.Mode == config.ModeManaged

	req := api.AuthPairStartRequest{
		Mode:       "display",
		DeviceName: opts.deviceName,
	}
	if opts.scan {
		req.Mode = "scan"
		tok, err := promptLine(stderr, stdin, "Paste pairing token: ")
		if err != nil {
			return fmt.Errorf("read pairing token: %w", err)
		}
		if tok == "" {
			return errors.New("pairing token is empty")
		}
		req.Payload = tok
	}

	start, err := cl.AuthPairStart(ctx, req)
	if err != nil {
		return err
	}

	cancelSession := func() {
		cctx, cancel := context.WithTimeout(context.Background(), pairCancelTimeout)
		defer cancel()
		_ = cl.AuthPairCancel(cctx, start.PairingId)
	}

	if start.Payload != "" {
		if err := printPairToken(stderr, start.Payload, opts.noQR); err != nil {
			cancelSession()
			return err
		}
		_, _ = fmt.Fprintln(stderr, "Waiting for the other device to scan...")
	}

	type sseItem struct {
		snap api.AuthPairSnapshot
		err  error
		done bool
	}
	ch := make(chan sseItem, 16)
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()

	go func() {
		err := streamCl.StreamAuthPairSubscribe(streamCtx, start.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.AuthPairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err != nil {
				return err
			}
			ch <- sseItem{snap: snap}
			return nil
		})
		ch <- sseItem{err: err, done: true}
	}()

	var (
		connectedShown bool
		codeSubmitted  bool
		offerConfirmed bool
		grantHandled   bool
		lastSnap       api.AuthPairSnapshot
		haveSnap       bool
	)

	for {
		select {
		case <-ctx.Done():
			cancelSession()
			return ctx.Err()
		case item := <-ch:
			if item.done {
				if haveSnap && lastSnap.State == "completed" {
					return writeIndentedJSON(cmd.OutOrStdout(), sanitizeAuthPairSnapshot(lastSnap))
				}
				if haveSnap && lastSnap.State == "failed" {
					return pairSnapshotFailure(lastSnap.Error)
				}
				if item.err != nil {
					return item.err
				}
				return errors.New("pairing stream closed before completion")
			}

			snap := item.snap
			lastSnap = snap
			haveSnap = true

			switch snap.State {
			case "connected":
				if !connectedShown {
					connectedShown = true
					_, _ = fmt.Fprintln(stderr, "Peer connected — approve this device on the account holder...")
				}

			case "awaiting_code":
				if codeSubmitted {
					continue
				}
				codeSubmitted = true
				code, err := promptLine(stderr, stdin, "Enter 6-digit verification code: ")
				if err != nil {
					cancelSession()
					return fmt.Errorf("read verification code: %w", err)
				}
				if err := cl.AuthPairSubmitCode(ctx, start.PairingId, code); err != nil {
					cancelSession()
					return err
				}

			case "offered":
				if offerConfirmed {
					continue
				}
				offerConfirmed = true
				if snap.Offer != nil {
					_, _ = fmt.Fprintf(stderr, "Account offer: account=%q name=%q network=%q\n",
						snap.Offer.AccountId, snap.Offer.AccountName, snap.Offer.NetworkId)
				}
				if !opts.yes {
					ok, err := promptYesNo(stderr, stdin, "Accept this account? [y/N]: ")
					if err != nil {
						cancelSession()
						return fmt.Errorf("read confirmation: %w", err)
					}
					if !ok {
						cancelSession()
						return errors.New("pairing rejected by user")
					}
				}
				if err := cl.AuthPairConfirm(ctx, start.PairingId); err != nil {
					cancelSession()
					return err
				}

			case "granted":
				if grantHandled {
					continue
				}
				grantHandled = true
				if managed {
					claimed, err := cl.AuthPairClaim(ctx, start.PairingId)
					if err != nil {
						cancelSession()
						return err
					}
					if _, err := cl.Authorize(ctx, api.AuthRequest{
						AccountKey: claimed.AccountKey,
						Replace:    opts.replace,
					}); err != nil {
						cancelSession()
						return err
					}
				} else {
					_, _ = fmt.Fprintln(stderr, "Account key received — booting account...")
				}

			case "completed":
				stopStream()
				return writeIndentedJSON(cmd.OutOrStdout(), sanitizeAuthPairSnapshot(snap))

			case "failed":
				stopStream()
				return pairSnapshotFailure(snap.Error)
			}
		}
	}
}

func runDevicePair(cmd *cobra.Command, opts devicePairOpts) error {
	if opts.display && opts.scan {
		return errors.New("--display and --scan are mutually exclusive")
	}

	ctx := cmd.Context()
	stderr := cmd.ErrOrStderr()
	stdin := bufio.NewReader(cmd.InOrStdin())
	cl := newClient(flags.Timeout)
	streamCl := newClient(0)

	req := api.DevicePairStartRequest{Mode: "scan"}
	if opts.display {
		req.Mode = "display"
	} else {
		tok, err := promptLine(stderr, stdin, "Paste pairing token: ")
		if err != nil {
			return fmt.Errorf("read pairing token: %w", err)
		}
		if tok == "" {
			return errors.New("pairing token is empty")
		}
		req.Payload = tok
	}

	start, err := cl.DevicePairStart(ctx, req)
	if err != nil {
		return err
	}

	cancelSession := func() {
		cctx, cancel := context.WithTimeout(context.Background(), pairCancelTimeout)
		defer cancel()
		_ = cl.DevicePairCancel(cctx, start.PairingId)
	}

	if start.Payload != "" {
		if err := printPairToken(stderr, start.Payload, opts.noQR); err != nil {
			cancelSession()
			return err
		}
		_, _ = fmt.Fprintln(stderr, "Waiting for the joining device to connect...")
	}

	type sseItem struct {
		snap api.DevicePairSnapshot
		err  error
		done bool
	}
	ch := make(chan sseItem, 16)
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()

	go func() {
		err := streamCl.StreamDevicePairSubscribe(streamCtx, start.PairingId, func(f client.SSEFrame) error {
			if f.Event != "snapshot" {
				return nil
			}
			var snap api.DevicePairSnapshot
			if err := json.Unmarshal(f.Data, &snap); err != nil {
				return err
			}
			ch <- sseItem{snap: snap}
			return nil
		})
		ch <- sseItem{err: err, done: true}
	}()

	var (
		approved     bool
		acceptShown  bool
		grantedShown bool
		lastSnap     api.DevicePairSnapshot
		haveSnap     bool
	)

	for {
		select {
		case <-ctx.Done():
			cancelSession()
			return ctx.Err()
		case item := <-ch:
			if item.done {
				if haveSnap && lastSnap.State == "completed" {
					return writeIndentedJSON(cmd.OutOrStdout(), sanitizeDevicePairSnapshot(lastSnap))
				}
				if haveSnap && lastSnap.State == "failed" {
					warnIfKeySent(stderr, lastSnap)
					return pairSnapshotFailure(lastSnap.Error)
				}
				if item.err != nil {
					return item.err
				}
				return errors.New("pairing stream closed before completion")
			}

			snap := item.snap
			lastSnap = snap
			haveSnap = true

			switch snap.State {
			case "awaiting_approval":
				if approved {
					continue
				}
				approved = true
				if snap.Peer != nil {
					_, _ = fmt.Fprintf(stderr, "Joining device [self-reported]: name=%q os=%q version=%q\n",
						snap.Peer.Name, snap.Peer.OS, snap.Peer.Version)
				}
				if !opts.yes {
					ok, err := promptYesNo(stderr, stdin, "Approve this device? [y/N]: ")
					if err != nil {
						cancelSession()
						return fmt.Errorf("read approval: %w", err)
					}
					if !ok {
						cancelSession()
						return errors.New("pairing rejected by user")
					}
				}
				confirmResp, err := cl.DevicePairConfirm(ctx, start.PairingId)
				if err != nil {
					cancelSession()
					return err
				}
				_, _ = fmt.Fprintf(stderr, "Verification code: %s\n", confirmResp.Code)

			case "awaiting_accept":
				if !acceptShown {
					acceptShown = true
					_, _ = fmt.Fprintln(stderr, "Code verified — waiting for the joining device to accept the account...")
				}

			case "granted":
				if !grantedShown {
					grantedShown = true
					_, _ = fmt.Fprintln(stderr, "Account key sent — waiting for the joining device to finish booting...")
				}

			case "completed":
				stopStream()
				return writeIndentedJSON(cmd.OutOrStdout(), sanitizeDevicePairSnapshot(snap))

			case "failed":
				stopStream()
				warnIfKeySent(stderr, snap)
				return pairSnapshotFailure(snap.Error)
			}
		}
	}
}

func printPairToken(w io.Writer, token string, noQR bool) error {
	if !noQR {
		art, err := qr.RenderTerminal(token)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, art); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "Pairing token: %s\n", token)
	return err
}

func promptLine(stderr io.Writer, r *bufio.Reader, prompt string) (string, error) {
	if _, err := io.WriteString(stderr, prompt); err != nil {
		return "", err
	}
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func promptYesNo(stderr io.Writer, r *bufio.Reader, prompt string) (bool, error) {
	ans, err := promptLine(stderr, r, prompt)
	if err != nil {
		return false, err
	}
	ans = strings.ToLower(ans)
	return ans == "y" || ans == "yes", nil
}

func warnIfKeySent(stderr io.Writer, snap api.DevicePairSnapshot) {
	if !snap.KeySent {
		return
	}
	_, _ = fmt.Fprintln(stderr, "WARNING: account key was already sent to the joining device before pairing ended; the other device may still boot this account.")
}

func sanitizeAuthPairSnapshot(snap api.AuthPairSnapshot) api.AuthPairSnapshot {
	snap.Payload = ""
	return snap
}

func sanitizeDevicePairSnapshot(snap api.DevicePairSnapshot) api.DevicePairSnapshot {
	snap.Payload = ""
	snap.Code = ""
	return snap
}

func pairSnapshotFailure(apiErr *api.APIError) error {
	if apiErr == nil {
		return errors.New("pairing failed")
	}
	return fmt.Errorf("pairing failed (%s): %s", apiErr.Code, apiErr.Message)
}

func writeIndentedJSON(w io.Writer, v any) error {
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(buf))
	return err
}
