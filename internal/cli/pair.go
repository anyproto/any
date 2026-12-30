package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/qr"
)

const (
	pairCancelTimeout  = 3 * time.Second
	maxPairDisplayID   = 128
	pairSSEBufferDepth = 16
)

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

// authPairCLIOutput extends AuthPairSnapshot with AccountKey when the CLI
// claims a key on a managed server, so the host can persist it for future boots.
type authPairCLIOutput struct {
	api.AuthPairSnapshot
	AccountKey string `json:"accountKey,omitempty"`
}

type lineResult struct {
	line string
	err  error
}

type lineReader struct {
	r         io.Reader
	lines     chan lineResult
	stop      chan struct{}
	startOnce sync.Once
	stopOnce  sync.Once
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{
		r:     r,
		lines: make(chan lineResult),
		stop:  make(chan struct{}),
	}
}

func (lr *lineReader) next() <-chan lineResult {
	lr.startOnce.Do(lr.start)
	return lr.lines
}

func (lr *lineReader) start() {
	br := bufio.NewReader(lr.r)
	go func() {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				if errors.Is(err, io.EOF) && line != "" {
					if !lr.emit(lineResult{line: strings.TrimSpace(line)}) {
						return
					}
				}
				lr.emit(lineResult{err: err})
				return
			}
			if !lr.emit(lineResult{line: strings.TrimSpace(line)}) {
				return
			}
		}
	}()
}

func (lr *lineReader) emit(res lineResult) bool {
	select {
	case lr.lines <- res:
		return true
	case <-lr.stop:
		return false
	}
}

func (lr *lineReader) close() {
	lr.stopOnce.Do(func() { close(lr.stop) })
}

type pairStderr struct {
	w           io.Writer
	needNewline bool
}

func (p *pairStderr) print(s string) {
	p.finishLine()
	_, _ = io.WriteString(p.w, s)
}

// printStatus writes a status line without a trailing newline so an 80x24
// terminal keeps the full 21-row QR code and 2-row token on screen.
func (p *pairStderr) printStatus(s string) {
	p.finishLine()
	_, _ = io.WriteString(p.w, s)
	p.needNewline = true
}

func (p *pairStderr) println(s string) {
	p.finishLine()
	_, _ = fmt.Fprintln(p.w, s)
}

func (p *pairStderr) printf(format string, args ...any) {
	p.finishLine()
	_, _ = fmt.Fprintf(p.w, format, args...)
}

func (p *pairStderr) finishLine() {
	if p.needNewline {
		_, _ = io.WriteString(p.w, "\n")
		p.needNewline = false
	}
}

type pairSSEItem[T any] struct {
	snap         T
	closedReason string
	err          error
	hasSnap      bool
	done         bool
}

type promptOutcome[T any] struct {
	line    string
	sseItem pairSSEItem[T]
	err     error
	fromSSE bool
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
	outErr := &pairStderr{w: cmd.ErrOrStderr()}
	defer outErr.finishLine()
	lr := newLineReader(cmd.InOrStdin())
	defer lr.close()

	cl := newClient(flags.Timeout)
	streamCl := newClient(0)

	authStatus, err := cl.AuthStatus(ctx)
	if err != nil {
		return err
	}
	managed := authStatus.Mode == config.ModeManaged
	if managed && (authStatus.Authorized || authStatus.Login != nil) && !opts.replace {
		return errors.New("server already runs an account; pass --replace to switch")
	}

	req := api.AuthPairStartRequest{
		Mode:       "display",
		DeviceName: opts.deviceName,
	}
	if opts.scan {
		req.Mode = "scan"
		tok, err := promptInitialLine(ctx, outErr, lr, "Paste pairing token: ")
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
		if err := printPairToken(outErr, start.Payload, opts.noQR); err != nil {
			cancelSession()
			return err
		}
		outErr.printStatus("Waiting for the other device to scan...")
	}

	ch, stopStream := startPairStream[api.AuthPairSnapshot](ctx, func(sctx context.Context, fn func(client.SSEFrame) error) error {
		return streamCl.StreamAuthPairSubscribe(sctx, start.PairingId, fn)
	})
	defer stopStream()

	var (
		connectedShown bool
		codeSubmitted  bool
		offerConfirmed bool
		grantHandled   bool
		claimedKey     string
		lastSnap       api.AuthPairSnapshot
		haveSnap       bool
	)

	finishItem := func(item pairSSEItem[api.AuthPairSnapshot]) error {
		if item.hasSnap {
			lastSnap, haveSnap = item.snap, true
		}
		if haveSnap && lastSnap.State == "completed" {
			stopStream()
			return writeIndentedJSON(cmd.OutOrStdout(), authPairCLIOutput{
				AuthPairSnapshot: sanitizeAuthPairSnapshot(lastSnap),
				AccountKey:       claimedKey,
			})
		}
		if haveSnap && lastSnap.State == "failed" {
			stopStream()
			return pairSnapshotFailure(lastSnap.Error)
		}
		cancelIfSafe := cancelSession
		if claimedKey != "" {
			cancelIfSafe = func() {}
		}
		return handleStreamDone(ctx, item.err, item.closedReason, cancelIfSafe)
	}

	for {
		if ctx.Err() != nil {
			if claimedKey == "" {
				cancelSession()
			}
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			if claimedKey == "" {
				cancelSession()
			}
			return ctx.Err()
		case item := <-ch:
			if item.done {
				return finishItem(item)
			}

			snap := item.snap
			lastSnap, haveSnap = snap, true

			switch snap.State {
			case "connected":
				if !connectedShown {
					connectedShown = true
					outErr.println("Peer connected — approve this device on the account holder...")
				}

			case "awaiting_code":
				if codeSubmitted {
					continue
				}
				for {
					out := promptWhileStreaming(ctx, outErr, lr, ch, isJoinerTerminal, func(s api.AuthPairSnapshot) {
						lastSnap, haveSnap = s, true
					}, "Enter 6-digit verification code: ")
					if out.fromSSE {
						return finishItem(out.sseItem)
					}
					if out.err != nil {
						cancelSession()
						return fmt.Errorf("read verification code: %w", out.err)
					}
					if err := pairing.ValidateCode(out.line); err != nil {
						outErr.println("Code must be 6 digits.")
						continue
					}
					if err := cl.AuthPairSubmitCode(ctx, start.PairingId, out.line); err != nil {
						var srvErr *client.ServerError
						if errors.As(err, &srvErr) && srvErr.API.Code == "pair.bad_code" {
							outErr.println("Code must be 6 digits.")
							continue
						}
						cancelSession()
						return err
					}
					codeSubmitted = true
					break
				}

			case "offered":
				if offerConfirmed {
					continue
				}
				offerConfirmed = true
				if snap.Offer != nil {
					o := sanitizePairOffer(*snap.Offer)
					outErr.printf("Account offer: account=%q name=%q network=%q\n", o.AccountId, o.AccountName, o.NetworkId)
				}
				if !opts.yes {
					out := promptWhileStreaming(ctx, outErr, lr, ch, isJoinerTerminal, func(s api.AuthPairSnapshot) {
						lastSnap, haveSnap = s, true
					}, "Accept this account? [y/N]: ")
					if out.fromSSE {
						return finishItem(out.sseItem)
					}
					if out.err != nil {
						cancelSession()
						return fmt.Errorf("read confirmation: %w", out.err)
					}
					if !isYesAnswer(out.line) {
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
					claimedKey = claimed.AccountKey
					// Use streamCl (no per-RPC --timeout) so a slow initial boot is not
					// aborted; ctx still cancels on Ctrl-C.
					if _, err := streamCl.Authorize(ctx, api.AuthRequest{
						AccountKey: claimed.AccountKey,
						Replace:    opts.replace,
					}); err != nil {
						var srvErr *client.ServerError
						if errors.As(err, &srvErr) {
							cancelSession()
						}
						return err
					}
				} else {
					outErr.println("Account key received — booting account...")
				}

			case "completed", "failed":
				return finishItem(item)
			}
		}
	}
}

func runDevicePair(cmd *cobra.Command, opts devicePairOpts) error {
	if opts.display && opts.scan {
		return errors.New("--display and --scan are mutually exclusive")
	}

	ctx := cmd.Context()
	outErr := &pairStderr{w: cmd.ErrOrStderr()}
	defer outErr.finishLine()
	lr := newLineReader(cmd.InOrStdin())
	defer lr.close()

	cl := newClient(flags.Timeout)
	streamCl := newClient(0)

	req := api.DevicePairStartRequest{Mode: "scan"}
	if opts.display {
		req.Mode = "display"
	} else {
		tok, err := promptInitialLine(ctx, outErr, lr, "Paste pairing token: ")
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
		if err := printPairToken(outErr, start.Payload, opts.noQR); err != nil {
			cancelSession()
			return err
		}
		outErr.printStatus("Waiting for the joining device to connect...")
	}

	ch, stopStream := startPairStream[api.DevicePairSnapshot](ctx, func(sctx context.Context, fn func(client.SSEFrame) error) error {
		return streamCl.StreamDevicePairSubscribe(sctx, start.PairingId, fn)
	})
	defer stopStream()

	var (
		approved     bool
		acceptShown  bool
		grantedShown bool
		lastSnap     api.DevicePairSnapshot
		haveSnap     bool
	)

	finishItem := func(item pairSSEItem[api.DevicePairSnapshot]) error {
		if item.hasSnap {
			lastSnap, haveSnap = item.snap, true
		}
		if haveSnap && lastSnap.State == "completed" {
			stopStream()
			return writeIndentedJSON(cmd.OutOrStdout(), sanitizeDevicePairSnapshot(lastSnap))
		}
		if haveSnap && lastSnap.State == "failed" {
			stopStream()
			warnIfKeySent(outErr, lastSnap)
			return pairSnapshotFailure(lastSnap.Error)
		}
		return handleStreamDone(ctx, item.err, item.closedReason, cancelSession)
	}

	for {
		if ctx.Err() != nil {
			cancelSession()
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			cancelSession()
			return ctx.Err()
		case item := <-ch:
			if item.done {
				return finishItem(item)
			}

			snap := item.snap
			lastSnap, haveSnap = snap, true

			switch snap.State {
			case "awaiting_approval":
				if approved {
					continue
				}
				approved = true
				if snap.Peer != nil {
					p := sanitizePairPeerInfo(*snap.Peer)
					outErr.printf("Joining device [self-reported]: name=%q os=%q version=%q\n", p.Name, p.OS, p.Version)
				}
				if !opts.yes {
					out := promptWhileStreaming(ctx, outErr, lr, ch, isHolderTerminal, func(s api.DevicePairSnapshot) {
						lastSnap, haveSnap = s, true
					}, "Approve this device? [y/N]: ")
					if out.fromSSE {
						return finishItem(out.sseItem)
					}
					if out.err != nil {
						cancelSession()
						return fmt.Errorf("read approval: %w", out.err)
					}
					if !isYesAnswer(out.line) {
						cancelSession()
						return errors.New("pairing rejected by user")
					}
				}
				confirmResp, err := cl.DevicePairConfirm(ctx, start.PairingId)
				if err != nil {
					cancelSession()
					return err
				}
				outErr.printf("Verification code: %s\n", confirmResp.Code)

			case "awaiting_accept":
				if !acceptShown {
					acceptShown = true
					outErr.println("Code verified — waiting for the joining device to accept the account...")
				}

			case "granted":
				if !grantedShown {
					grantedShown = true
					outErr.println("Account key sent — waiting for the joining device to finish booting...")
				}

			case "completed", "failed":
				return finishItem(item)
			}
		}
	}
}

func startPairStream[T any](
	ctx context.Context,
	subscribe func(context.Context, func(client.SSEFrame) error) error,
) (<-chan pairSSEItem[T], context.CancelFunc) {
	streamCtx, stop := context.WithCancel(ctx)
	ch := make(chan pairSSEItem[T], pairSSEBufferDepth)
	go func() {
		var closedReason string
		err := subscribe(streamCtx, func(f client.SSEFrame) error {
			switch f.Event {
			case "snapshot":
				var snap T
				if err := json.Unmarshal(f.Data, &snap); err != nil {
					return err
				}
				select {
				case ch <- pairSSEItem[T]{snap: snap, hasSnap: true}:
				case <-streamCtx.Done():
					return streamCtx.Err()
				}
			case "closed":
				var cl api.SubscribeClosed
				if err := json.Unmarshal(f.Data, &cl); err == nil && cl.Reason != "" {
					closedReason = cl.Reason
				}
			}
			return nil
		})
		ch <- pairSSEItem[T]{closedReason: closedReason, err: err, done: true}
	}()
	return ch, stop
}

func promptInitialLine(ctx context.Context, outErr *pairStderr, lr *lineReader, prompt string) (string, error) {
	outErr.print(prompt)
	select {
	case <-ctx.Done():
		outErr.println("")
		return "", ctx.Err()
	case res := <-lr.next():
		if res.err != nil {
			outErr.println("")
			return "", res.err
		}
		return res.line, nil
	}
}

func promptWhileStreaming[T any](
	ctx context.Context,
	outErr *pairStderr,
	lr *lineReader,
	ch <-chan pairSSEItem[T],
	isTerminal func(T) bool,
	onSnap func(T),
	prompt string,
) promptOutcome[T] {
	outErr.print(prompt)
	for {
		select {
		case <-ctx.Done():
			outErr.println("")
			return promptOutcome[T]{err: ctx.Err()}
		case item := <-ch:
			if item.done || (item.hasSnap && isTerminal(item.snap)) {
				outErr.println("")
				return promptOutcome[T]{sseItem: item, fromSSE: true}
			}
			if item.hasSnap {
				onSnap(item.snap)
			}
		case res := <-lr.next():
			if res.err != nil {
				outErr.println("")
				return promptOutcome[T]{err: res.err}
			}
			return promptOutcome[T]{line: res.line}
		}
	}
}

func handleStreamDone(
	ctx context.Context,
	itemErr error,
	closedReason string,
	cancelSession func(),
) error {
	if ctx.Err() != nil {
		cancelSession()
		return ctx.Err()
	}
	if closedReason == "" {
		cancelSession()
		if itemErr != nil {
			return itemErr
		}
		return &client.StreamError{Err: errors.New("pairing stream closed before completion")}
	}
	if closedReason == api.SubscribeClosedServerShutdown {
		return &client.ServerError{
			Status: http.StatusServiceUnavailable,
			API: api.APIError{
				Code:    "server.shutting_down",
				Message: "pairing stream closed: " + closedReason,
			},
		}
	}
	return fmt.Errorf("pairing stream closed: %s", closedReason)
}

func isJoinerTerminal(s api.AuthPairSnapshot) bool {
	return s.State == "completed" || s.State == "failed"
}

func isHolderTerminal(s api.DevicePairSnapshot) bool {
	return s.State == "completed" || s.State == "failed"
}

func isYesAnswer(ans string) bool {
	ans = strings.ToLower(ans)
	return ans == "y" || ans == "yes"
}

func printPairToken(outErr *pairStderr, token string, noQR bool) error {
	outErr.finishLine()
	if !noQR {
		art, err := qr.RenderTerminal(token)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(outErr.w, art); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(outErr.w, "Pairing token: %s\n", token)
	return err
}

func warnIfKeySent(outErr *pairStderr, snap api.DevicePairSnapshot) {
	if !snap.KeySent {
		return
	}
	outErr.println("WARNING: account key was already sent to the joining device before pairing ended; the other device may still boot this account.")
}

func sanitizePairOffer(o api.PairOffer) api.PairOffer {
	o.AccountId = sanitizeDisplayText(o.AccountId, maxPairDisplayID)
	o.AccountName = sanitizeDisplayText(o.AccountName, pairing.MaxAccountNameRunes)
	o.NetworkId = sanitizeDisplayText(o.NetworkId, maxPairDisplayID)
	return o
}

func sanitizePairPeerInfo(p api.PairPeerInfo) api.PairPeerInfo {
	p.Name = sanitizeDisplayText(p.Name, pairing.MaxNameRunes)
	p.OS = sanitizeDisplayText(p.OS, pairing.MaxOSRunes)
	p.Version = sanitizeDisplayText(p.Version, pairing.MaxVersionRunes)
	return p
}

func sanitizeAuthPairSnapshot(snap api.AuthPairSnapshot) api.AuthPairSnapshot {
	snap.Payload = ""
	snap.AccountId = sanitizeDisplayText(snap.AccountId, maxPairDisplayID)
	snap.PeerId = sanitizeDisplayText(snap.PeerId, maxPairDisplayID)
	if snap.Offer != nil {
		clean := sanitizePairOffer(*snap.Offer)
		snap.Offer = &clean
	}
	return snap
}

func sanitizeDevicePairSnapshot(snap api.DevicePairSnapshot) api.DevicePairSnapshot {
	snap.Payload = ""
	snap.Code = ""
	snap.PeerId = sanitizeDisplayText(snap.PeerId, maxPairDisplayID)
	if snap.Peer != nil {
		clean := sanitizePairPeerInfo(*snap.Peer)
		snap.Peer = &clean
	}
	return snap
}

func sanitizeDisplayText(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*4))
	n := 0
	for _, r := range s {
		if !isSafeDisplayRune(r) {
			continue
		}
		if maxRunes > 0 && n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func isSafeDisplayRune(r rune) bool {
	if r == utf8.RuneError || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
		return false
	}
	if unicode.Is(unicode.Cf, r) {
		return r == '\u200c' || r == '\u200d' || r == '\u200e' || r == '\u200f' ||
			(r >= '\U000e0030' && r <= '\U000e0039') ||
			(r >= '\U000e0061' && r <= '\U000e007a') ||
			r == '\U000e007f'
	}
	return true
}

func pairSnapshotFailure(apiErr *api.APIError) error {
	if apiErr == nil {
		return errors.New("pairing failed")
	}
	if isServerFailureCode(apiErr.Code) {
		return &client.ServerError{
			Status: http.StatusInternalServerError,
			API:    *apiErr,
		}
	}
	return fmt.Errorf("pairing failed (%s): %s", apiErr.Code, apiErr.Message)
}

func isServerFailureCode(code string) bool {
	return code == "internal" ||
		code == "pair.boot_failed" ||
		strings.HasPrefix(code, "storage.") ||
		strings.HasPrefix(code, "server.") ||
		strings.HasPrefix(code, "sdk.")
}

func writeIndentedJSON(w io.Writer, v any) error {
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(buf))
	return err
}
