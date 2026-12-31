package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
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
	pairCancelTimeout    = 3 * time.Second
	pairStartCancelGrace = 150 * time.Millisecond
	pairClaimMinTimeout  = 30 * time.Second
	maxPairDisplayID     = 128
	pairSSEBufferDepth   = 16
	maxPromptRetries     = 32
)

var pairClaimCancelGrace = 5 * time.Second

// pairAuthOutcome carries post-claim authorization state for exit normalization.
type pairAuthOutcome struct {
	authorized bool
	uncertain  bool
}

// authPairOpts holds CLI flags for `any auth pair`.
type authPairOpts struct {
	deviceName string
	scan       bool
	replace    bool
	yes        bool
	noQR       bool
	invertQR   bool
}

// devicePairOpts holds CLI flags for `any devices pair`.
type devicePairOpts struct {
	display  bool
	scan     bool
	yes      bool
	noQR     bool
	invertQR bool
}

// authPairCLIOutput extends AuthPairSnapshot with AccountKey when the CLI
// claims a key on a managed server, so the host can persist it for future boots.
type authPairCLIOutput struct {
	api.AuthPairSnapshot
	AccountKey string `json:"accountKey,omitempty"`
}

// lineResult carries one trimmed stdin line or read error from lineReader.
type lineResult struct {
	line string
	err  error
}

// lineReader reads trimmed stdin lines asynchronously so interactive prompts
// can be interrupted by signals or terminal SSE frames.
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

// pairStderr tracks whether a no-newline status line is open on stderr so
// subsequent prompts or warnings always begin on a fresh line.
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

// pairSSEItem delivers one parsed pairing SSE snapshot or stream termination.
type pairSSEItem[T any] struct {
	snap         T
	closedReason string
	err          error
	hasSnap      bool
	done         bool
}

// promptOutcome reports whether an interactive prompt ended with user input,
// an error/signal, or a terminal SSE update from the server.
type promptOutcome[T any] struct {
	line    string
	sseItem pairSSEItem[T]
	err     error
	fromSSE bool
}

// pairStreamPrompt multiplexes interactive stdin prompts with live SSE updates
// and cancellation signals.
type pairStreamPrompt[T any] struct {
	ctx        context.Context
	outErr     *pairStderr
	lr         *lineReader
	ch         <-chan pairSSEItem[T]
	isTerminal func(T) bool
	onSnap     func(T)
}

func (p *pairStreamPrompt[T]) readLine(prompt string) promptOutcome[T] {
	p.outErr.print(prompt)
	for {
		select {
		case <-p.ctx.Done():
			return promptOutcome[T]{err: p.ctx.Err()}
		case item := <-p.ch:
			if item.done || (item.hasSnap && p.isTerminal(item.snap)) {
				p.outErr.println("")
				return promptOutcome[T]{sseItem: item, fromSSE: true}
			}
			if item.hasSnap {
				p.onSnap(item.snap)
			}
		case res := <-p.lr.next():
			if res.err != nil {
				p.outErr.println("")
				return promptOutcome[T]{err: res.err}
			}
			return promptOutcome[T]{line: res.line}
		}
	}
}

// authPairRunner drives the interactive joiner CLI workflow (`any auth pair`).
type authPairRunner struct {
	parentCtx          context.Context
	ctx                context.Context
	opts               authPairOpts
	stdout             io.Writer
	outErr             *pairStderr
	lr                 *lineReader
	cl                 *client.Client
	streamCl           *client.Client
	ch                 <-chan pairSSEItem[api.AuthPairSnapshot]
	stopStream         context.CancelFunc
	pairingID          string
	mode               string
	managed            bool
	connectedShown     bool
	codeSubmitted      bool
	offerConfirmed     bool
	grantHandled       bool
	authorizedOnServer bool
	authorizeUncertain bool
	claimedAccount     string
	claimedKey         string
	lastSnap           api.AuthPairSnapshot
	haveSnap           bool
	outputPrinted      bool
}

func (r *authPairRunner) run() (err error) {
	defer func() {
		if writeErr := r.emitClaimedKeyIfUnprinted(); writeErr != nil {
			if err == nil {
				err = writeErr
			} else {
				err = fmt.Errorf("%w; %v", err, writeErr)
			}
		}
		err = normalizePairExitErr(r.parentCtx, r.ctx, pairAuthOutcome{
			authorized: r.authorizedOnServer,
			uncertain:  r.authorizeUncertain,
		}, err)
	}()

	if err := r.preflightAndStart(); err != nil {
		return err
	}

	r.ch, r.stopStream = startPairStream[api.AuthPairSnapshot](r.ctx, func(sctx context.Context, fn func(client.SSEFrame) error) error {
		return r.streamCl.StreamAuthPairSubscribe(sctx, r.pairingID, fn)
	})
	defer r.stopStream()

	for {
		if r.ctx.Err() != nil {
			if r.claimedKey == "" {
				r.cancelSession()
			}
			return r.ctx.Err()
		}
		select {
		case <-r.ctx.Done():
			if r.claimedKey == "" {
				r.cancelSession()
			}
			return r.ctx.Err()
		case item := <-r.ch:
			if item.done {
				return r.finishItem(item)
			}
			done, err := r.handleSnapshot(item)
			if done || err != nil {
				return err
			}
		}
	}
}

func (r *authPairRunner) preflightAndStart() error {
	authStatus, err := r.cl.AuthStatus(r.ctx)
	if err != nil {
		return err
	}
	r.managed = authStatus.Mode == config.ModeManaged
	if r.managed && isNullDeviceWriter(r.stdout) {
		return fmt.Errorf("managed pairing requires writable stdout for the claimed accountKey JSON (stdout points to %s)", os.DevNull)
	}
	if r.managed && (authStatus.Authorized || authStatus.Login != nil) && !r.opts.replace {
		return errors.New("server already runs an account; pass --replace to switch")
	}

	req := api.AuthPairStartRequest{
		Mode:       "display",
		DeviceName: r.opts.deviceName,
	}
	if r.opts.scan {
		req.Mode = "scan"
		tok, err := promptInitialLine(r.ctx, r.outErr, r.lr, "Paste pairing token: ")
		if err != nil {
			return fmt.Errorf("read pairing token: %w", err)
		}
		if tok == "" {
			return errors.New("pairing token is empty")
		}
		req.Payload = tok
	}
	r.mode = req.Mode

	postCtx, stopPost := pairStartContext(r.ctx)
	start, err := r.cl.AuthPairStart(postCtx, req)
	stopPost()
	if err != nil {
		return err
	}
	r.pairingID = start.PairingId
	if r.ctx.Err() != nil {
		r.cancelSession()
		return r.ctx.Err()
	}

	if start.Payload != "" {
		if err := printPairToken(r.outErr, start.Payload, r.opts.noQR, r.opts.invertQR); err != nil {
			r.cancelSession()
			return err
		}
		r.outErr.printStatus("Waiting for the other device to scan...")
	}
	return nil
}

func (r *authPairRunner) handleSnapshot(item pairSSEItem[api.AuthPairSnapshot]) (done bool, err error) {
	snap := item.snap
	r.lastSnap, r.haveSnap = snap, true

	switch snap.State {
	case "connected":
		if !r.connectedShown {
			r.connectedShown = true
			r.outErr.println("Peer connected — approve this device on the account holder...")
		}
	case "awaiting_code":
		if r.codeSubmitted {
			return false, nil
		}
		return r.promptCode()
	case "offered":
		if r.offerConfirmed {
			return false, nil
		}
		r.offerConfirmed = true
		return r.promptOffer(snap)
	case "granted":
		if r.grantHandled {
			return false, nil
		}
		r.grantHandled = true
		return r.handleGrant()
	case "completed", "failed":
		return true, r.finishItem(item)
	}
	return false, nil
}

func (r *authPairRunner) promptCode() (done bool, err error) {
	p := pairStreamPrompt[api.AuthPairSnapshot]{
		ctx:        r.ctx,
		outErr:     r.outErr,
		lr:         r.lr,
		ch:         r.ch,
		isTerminal: isJoinerTerminal,
		onSnap:     func(s api.AuthPairSnapshot) { r.lastSnap, r.haveSnap = s, true },
	}
	invalid := 0
	for {
		out := p.readLine("Enter 6-digit verification code: ")
		if out.fromSSE {
			return true, r.finishItem(out.sseItem)
		}
		if out.err != nil {
			r.cancelSession()
			return true, fmt.Errorf("read verification code: %w", out.err)
		}
		if err := pairing.ValidateCode(out.line); err != nil {
			r.outErr.println("Code must be 6 digits.")
			invalid++
			if invalid >= maxPromptRetries {
				r.cancelSession()
				return true, errors.New("too many invalid verification code attempts")
			}
			continue
		}
		if err := r.cl.AuthPairSubmitCode(r.ctx, r.pairingID, out.line); err != nil {
			var srvErr *client.ServerError
			if errors.As(err, &srvErr) && srvErr.API.Code == "pair.bad_code" {
				r.outErr.println("Code must be 6 digits.")
				invalid++
				if invalid >= maxPromptRetries {
					r.cancelSession()
					return true, errors.New("too many invalid verification code attempts")
				}
				continue
			}
			r.cancelSession()
			return true, err
		}
		r.codeSubmitted = true
		return false, nil
	}
}

func (r *authPairRunner) promptOffer(snap api.AuthPairSnapshot) (done bool, err error) {
	if snap.Offer != nil {
		o := sanitizePairOffer(*snap.Offer)
		r.outErr.printf("Account offer: account=%q name=%q network=%q\n", o.AccountId, o.AccountName, o.NetworkId)
	}
	if !r.opts.yes {
		p := pairStreamPrompt[api.AuthPairSnapshot]{
			ctx:        r.ctx,
			outErr:     r.outErr,
			lr:         r.lr,
			ch:         r.ch,
			isTerminal: isJoinerTerminal,
			onSnap:     func(s api.AuthPairSnapshot) { r.lastSnap, r.haveSnap = s, true },
		}
		blanks := 0
		for {
			out := p.readLine("Accept this account? [y/N]: ")
			if out.fromSSE {
				return true, r.finishItem(out.sseItem)
			}
			if out.err != nil {
				r.cancelSession()
				return true, fmt.Errorf("read confirmation: %w", out.err)
			}
			if out.line == "" {
				blanks++
				if blanks >= maxPromptRetries {
					r.cancelSession()
					return true, errors.New("too many blank responses at confirmation prompt")
				}
				continue
			}
			if !isYesAnswer(out.line) {
				r.cancelSession()
				return true, errors.New("pairing rejected by user")
			}
			break
		}
	}
	if err := r.cl.AuthPairConfirm(r.ctx, r.pairingID); err != nil {
		r.cancelSession()
		return true, err
	}
	return false, nil
}

func (r *authPairRunner) handleGrant() (done bool, err error) {
	if !r.managed {
		r.outErr.println("Account key received — booting account...")
		return false, nil
	}
	if r.ctx.Err() != nil {
		r.cancelSession()
		return true, r.ctx.Err()
	}
	claimCtx, stopClaim := pairClaimContext(r.ctx, max(flags.Timeout, pairClaimMinTimeout))
	claimed, err := r.streamCl.AuthPairClaim(claimCtx, r.pairingID)
	stopClaim()
	if err != nil {
		r.cancelSession()
		return true, err
	}
	r.claimedAccount = claimed.AccountId
	r.claimedKey = claimed.AccountKey
	authCtx, stopAuth := pairGraceContext(r.ctx, 0, pairClaimCancelGrace)
	_, err = r.streamCl.Authorize(authCtx, api.AuthRequest{
		AccountKey: claimed.AccountKey,
		Replace:    r.opts.replace,
	})
	stopAuth()
	if err != nil {
		var srvErr *client.ServerError
		if errors.As(err, &srvErr) {
			r.cancelSession()
		} else {
			r.authorizeUncertain = true
		}
		return true, err
	}
	r.authorizedOnServer = true
	return false, nil
}

func (r *authPairRunner) finishItem(item pairSSEItem[api.AuthPairSnapshot]) error {
	if item.hasSnap {
		r.lastSnap, r.haveSnap = item.snap, true
	}
	if r.haveSnap && r.lastSnap.State == "completed" {
		r.stopStream()
		return r.writeAuthOutput(r.lastSnap)
	}
	if r.haveSnap && r.lastSnap.State == "failed" {
		r.stopStream()
		return pairSnapshotFailure(r.lastSnap.Error)
	}
	cancelFn := r.cancelSession
	if r.claimedKey != "" {
		cancelFn = func() {}
	}
	return handleStreamDone(r.ctx, item.err, item.closedReason, cancelFn)
}

func (r *authPairRunner) cancelSession() {
	if r.pairingID == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), pairCancelTimeout)
	defer cancel()
	warnCancelFailure(r.outErr, r.cl.AuthPairCancel(cctx, r.pairingID))
	if !r.managed && !r.authorizedOnServer {
		r.refreshStandaloneAfterCancel(cctx)
	}
}

func (r *authPairRunner) refreshStandaloneAfterCancel(ctx context.Context) {
	deadline := time.Now().Add(250 * time.Millisecond)
	for {
		snap, err := r.cl.AuthPairGet(ctx, r.pairingID)
		if err != nil || snap == nil {
			return
		}
		r.lastSnap, r.haveSnap = *snap, true
		if snap.State == "completed" {
			r.authorizedOnServer = true
			return
		}
		if snap.State != "granted" || !time.Now().Before(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (r *authPairRunner) writeAuthOutput(snap api.AuthPairSnapshot) error {
	r.outputPrinted = true
	var err error
	if r.claimedKey != "" && isNullDeviceWriter(r.stdout) {
		err = fmt.Errorf("stdout points to %s", os.DevNull)
	} else {
		err = writeIndentedJSON(r.stdout, authPairCLIOutput{
			AuthPairSnapshot: sanitizeAuthPairSnapshot(snap),
			AccountKey:       r.claimedKey,
		})
	}
	if err != nil {
		if r.claimedKey != "" {
			if r.authorizedOnServer {
				r.outErr.println("ERROR: account key was claimed and authorized on the managed server, but writing it to stdout failed; the one-shot claim cannot be repeated — check GET /v1/auth (or pair with --replace to obtain a new grant).")
			} else {
				r.outErr.println("ERROR: account key was claimed from the server, but writing it to stdout failed; the one-shot claim cannot be repeated — check GET /v1/auth in case the server finished authorizing, or pair again to obtain a new grant.")
			}
		}
		return fmt.Errorf("write pairing output to stdout: %w", err)
	}
	if r.claimedKey != "" {
		switch {
		case r.authorizedOnServer:
			r.outErr.println("Paired and authorized on server; full account key JSON written to stdout — store it securely.")
		case r.authorizeUncertain:
			r.outErr.println("Full account key JSON written to stdout — store it securely; POST /v1/auth outcome is unknown, so check GET /v1/auth before retrying.")
		default:
			r.outErr.println("Full account key JSON written to stdout — store it securely before retrying POST /v1/auth.")
		}
	}
	return nil
}

func (r *authPairRunner) emitClaimedKeyIfUnprinted() error {
	if r.claimedKey == "" || r.outputPrinted {
		return nil
	}
	snap := r.lastSnap
	if !r.haveSnap {
		snap = api.AuthPairSnapshot{
			PairingId: r.pairingID,
			Mode:      r.mode,
			State:     "granted",
		}
	}
	if snap.AccountId == "" {
		snap.AccountId = r.claimedAccount
	}
	return r.writeAuthOutput(snap)
}

// devicePairRunner drives the interactive holder CLI workflow (`any devices pair`).
type devicePairRunner struct {
	parentCtx    context.Context
	ctx          context.Context
	opts         devicePairOpts
	stdout       io.Writer
	outErr       *pairStderr
	lr           *lineReader
	cl           *client.Client
	streamCl     *client.Client
	ch           <-chan pairSSEItem[api.DevicePairSnapshot]
	stopStream   context.CancelFunc
	pairingID    string
	approved     bool
	acceptShown  bool
	grantedShown bool
	sawKeySent   bool
	completed    bool
	lastSnap     api.DevicePairSnapshot
	haveSnap     bool
}

func (r *devicePairRunner) run() (err error) {
	defer func() {
		if r.sawKeySent && !r.completed {
			warnKeySent(r.outErr)
		}
		err = normalizePairExitErr(r.parentCtx, r.ctx, pairAuthOutcome{}, err)
	}()

	req := api.DevicePairStartRequest{Mode: "scan"}
	if r.opts.display {
		req.Mode = "display"
	} else {
		tok, err := promptInitialLine(r.ctx, r.outErr, r.lr, "Paste pairing token: ")
		if err != nil {
			return fmt.Errorf("read pairing token: %w", err)
		}
		if tok == "" {
			return errors.New("pairing token is empty")
		}
		req.Payload = tok
	}

	postCtx, stopPost := pairStartContext(r.ctx)
	start, err := r.cl.DevicePairStart(postCtx, req)
	stopPost()
	if err != nil {
		return err
	}
	r.pairingID = start.PairingId
	if r.ctx.Err() != nil {
		r.cancelSession()
		return r.ctx.Err()
	}

	if start.Payload != "" {
		if err := printPairToken(r.outErr, start.Payload, r.opts.noQR, r.opts.invertQR); err != nil {
			r.cancelSession()
			return err
		}
		r.outErr.printStatus("Waiting for the joining device to connect...")
	}

	r.ch, r.stopStream = startPairStream[api.DevicePairSnapshot](r.ctx, func(sctx context.Context, fn func(client.SSEFrame) error) error {
		return r.streamCl.StreamDevicePairSubscribe(sctx, r.pairingID, fn)
	})
	defer r.stopStream()

	for {
		if r.ctx.Err() != nil {
			r.cancelSession()
			return r.ctx.Err()
		}
		select {
		case <-r.ctx.Done():
			r.cancelSession()
			return r.ctx.Err()
		case item := <-r.ch:
			if item.done {
				return r.finishItem(item)
			}
			done, err := r.handleSnapshot(item)
			if done || err != nil {
				return err
			}
		}
	}
}

func (r *devicePairRunner) noteSnap(snap api.DevicePairSnapshot) {
	r.lastSnap, r.haveSnap = snap, true
	if snap.KeySent || snap.State == "granted" {
		r.sawKeySent = true
	}
}

func (r *devicePairRunner) handleSnapshot(item pairSSEItem[api.DevicePairSnapshot]) (done bool, err error) {
	snap := item.snap
	r.noteSnap(snap)

	switch snap.State {
	case "awaiting_approval":
		if r.approved {
			return false, nil
		}
		r.approved = true
		return r.promptApproval(snap)
	case "awaiting_accept":
		if !r.acceptShown {
			r.acceptShown = true
			r.outErr.println("Code verified — waiting for the joining device to accept the account...")
		}
	case "granted":
		if !r.grantedShown {
			r.grantedShown = true
			r.outErr.println("Account key sent — waiting for the joining device to finish booting...")
		}
	case "completed", "failed":
		return true, r.finishItem(item)
	}
	return false, nil
}

func (r *devicePairRunner) promptApproval(snap api.DevicePairSnapshot) (done bool, err error) {
	if snap.Peer != nil {
		p := sanitizePairPeerInfo(*snap.Peer)
		r.outErr.printf("Joining device [self-reported]: name=%q os=%q version=%q\n", p.Name, p.OS, p.Version)
	}
	if !r.opts.yes {
		p := pairStreamPrompt[api.DevicePairSnapshot]{
			ctx:        r.ctx,
			outErr:     r.outErr,
			lr:         r.lr,
			ch:         r.ch,
			isTerminal: isHolderTerminal,
			onSnap:     r.noteSnap,
		}
		blanks := 0
		for {
			out := p.readLine("Approve this device? [y/N]: ")
			if out.fromSSE {
				return true, r.finishItem(out.sseItem)
			}
			if out.err != nil {
				r.cancelSession()
				return true, fmt.Errorf("read approval: %w", out.err)
			}
			if out.line == "" {
				blanks++
				if blanks >= maxPromptRetries {
					r.cancelSession()
					return true, errors.New("too many blank responses at confirmation prompt")
				}
				continue
			}
			if !isYesAnswer(out.line) {
				r.cancelSession()
				return true, errors.New("pairing rejected by user")
			}
			break
		}
	}
	confirmResp, err := r.cl.DevicePairConfirm(r.ctx, r.pairingID)
	if err != nil {
		r.cancelSession()
		return true, err
	}
	r.outErr.printf("Verification code: %s\n", confirmResp.Code)
	return false, nil
}

func (r *devicePairRunner) finishItem(item pairSSEItem[api.DevicePairSnapshot]) error {
	if item.hasSnap {
		r.noteSnap(item.snap)
	}
	if r.haveSnap && r.lastSnap.State == "completed" {
		r.stopStream()
		r.completed = true
		return writeIndentedJSON(r.stdout, sanitizeDevicePairSnapshot(r.lastSnap))
	}
	if r.haveSnap && r.lastSnap.State == "failed" {
		r.stopStream()
		return pairSnapshotFailure(r.lastSnap.Error)
	}
	return handleStreamDone(r.ctx, item.err, item.closedReason, r.cancelSession)
}

func (r *devicePairRunner) cancelSession() {
	if r.pairingID == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), pairCancelTimeout)
	defer cancel()
	warnCancelFailure(r.outErr, r.cl.DevicePairCancel(cctx, r.pairingID))
	if !r.sawKeySent {
		if snap, err := r.cl.DevicePairGet(cctx, r.pairingID); err == nil && snap != nil {
			r.noteSnap(*snap)
		}
	}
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
			if !cmd.Flags().Changed("invert-qr") {
				opts.invertQR = qr.DetectLightTerminal(os.Getenv("COLORFGBG"))
			}
			return runAuthPair(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&opts.scan, "scan", false, "read the holder's ANYPAIR1 pairing token from stdin instead of displaying one")
	cmd.Flags().StringVar(&opts.deviceName, "device-name", "", "display name shown to the holder and seeded into the device registry")
	cmd.Flags().BoolVar(&opts.replace, "replace", false, "on a managed server, pass replace:true to POST /v1/auth after claiming the key")
	cmd.Flags().BoolVar(&opts.yes, "yes", false, "accept the offered account without prompting")
	cmd.Flags().BoolVar(&opts.noQR, "no-qr", false, "suppress terminal QR code output in display mode")
	cmd.Flags().BoolVar(&opts.invertQR, "invert-qr", false, "render QR code for light-background terminals (auto-detected from COLORFGBG)")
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
			if !cmd.Flags().Changed("invert-qr") {
				opts.invertQR = qr.DetectLightTerminal(os.Getenv("COLORFGBG"))
			}
			return runDevicePair(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&opts.display, "display", false, "display a QR code and ANYPAIR1 token instead of scanning one from stdin")
	cmd.Flags().BoolVar(&opts.scan, "scan", false, "read the joining device's ANYPAIR1 token from stdin (default)")
	cmd.Flags().BoolVar(&opts.yes, "yes", false, "approve the connected joining device without prompting")
	cmd.Flags().BoolVar(&opts.noQR, "no-qr", false, "suppress terminal QR code output in --display mode")
	cmd.Flags().BoolVar(&opts.invertQR, "invert-qr", false, "render QR code for light-background terminals (auto-detected from COLORFGBG)")
	return cmd
}

func runAuthPair(cmd *cobra.Command, opts authPairOpts) error {
	ignoreBrokenPipe()
	parentCtx := cmd.Context()
	sigCtx, stopSig := notifyPairSignals(parentCtx)
	defer stopSig()

	outErr := &pairStderr{w: cmd.ErrOrStderr()}
	defer outErr.finishLine()
	lr := newLineReader(cmd.InOrStdin())
	defer lr.close()

	r := &authPairRunner{
		parentCtx: parentCtx,
		ctx:       sigCtx,
		opts:      opts,
		stdout:    cmd.OutOrStdout(),
		outErr:    outErr,
		lr:        lr,
		cl:        newClient(flags.Timeout),
		streamCl:  newClient(0).WithoutTimeout(),
	}
	return r.run()
}

func runDevicePair(cmd *cobra.Command, opts devicePairOpts) error {
	if opts.display && opts.scan {
		return errors.New("--display and --scan are mutually exclusive")
	}

	ignoreBrokenPipe()
	parentCtx := cmd.Context()
	sigCtx, stopSig := notifyPairSignals(parentCtx)
	defer stopSig()

	outErr := &pairStderr{w: cmd.ErrOrStderr()}
	defer outErr.finishLine()
	lr := newLineReader(cmd.InOrStdin())
	defer lr.close()

	r := &devicePairRunner{
		parentCtx: parentCtx,
		ctx:       sigCtx,
		opts:      opts,
		stdout:    cmd.OutOrStdout(),
		outErr:    outErr,
		lr:        lr,
		cl:        newClient(flags.Timeout),
		streamCl:  newClient(0).WithoutTimeout(),
	}
	return r.run()
}

func notifyPairSignals(parentCtx context.Context) (context.Context, func()) {
	sigs := pairSignals()
	if len(sigs) == 0 {
		return parentCtx, func() {}
	}
	return signal.NotifyContext(parentCtx, sigs...)
}

func pairStartContext(sigCtx context.Context) (context.Context, func()) {
	return pairGraceContext(sigCtx, 0, pairStartCancelGrace)
}

func pairClaimContext(sigCtx context.Context, timeout time.Duration) (context.Context, func()) {
	return pairGraceContext(sigCtx, timeout, pairClaimCancelGrace)
}

func pairGraceContext(sigCtx context.Context, totalTimeout, cancelGrace time.Duration) (context.Context, func()) {
	var (
		opCtx    context.Context
		opCancel context.CancelFunc
	)
	if totalTimeout > 0 {
		opCtx, opCancel = context.WithTimeout(context.Background(), totalTimeout)
	} else {
		opCtx, opCancel = context.WithCancel(context.Background())
	}
	var (
		mu    sync.Mutex
		timer *time.Timer
	)
	stopWatch := context.AfterFunc(sigCtx, func() {
		mu.Lock()
		if opCtx.Err() == nil {
			timer = time.AfterFunc(cancelGrace, opCancel)
		}
		mu.Unlock()
	})
	return opCtx, func() {
		stopWatch()
		mu.Lock()
		if timer != nil {
			timer.Stop()
		}
		mu.Unlock()
		opCancel()
	}
}

func normalizePairExitErr(parentCtx, sigCtx context.Context, outcome pairAuthOutcome, err error) error {
	if err == nil {
		return nil
	}
	if sigCtx.Err() != nil && parentCtx.Err() == nil {
		switch {
		case outcome.authorized:
			return errors.New("pairing authorized on server before signal")
		case outcome.uncertain:
			return errors.New("pairing interrupted by signal while POST /v1/auth was in flight — login outcome is unknown; check GET /v1/auth")
		default:
			return errors.New("pairing interrupted by signal")
		}
	}
	if parentCtx.Err() != nil {
		return parentCtx.Err()
	}
	return err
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
		return "", ctx.Err()
	case res := <-lr.next():
		if res.err != nil {
			outErr.println("")
			return "", res.err
		}
		return res.line, nil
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

func printPairToken(outErr *pairStderr, token string, noQR, invertQR bool) error {
	outErr.finishLine()
	if !noQR {
		art, err := qr.RenderTerminalForTheme(token, invertQR)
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

func warnCancelFailure(outErr *pairStderr, err error) {
	if err == nil {
		return
	}
	var srvErr *client.ServerError
	if errors.As(err, &srvErr) && (srvErr.Status == http.StatusNotFound || srvErr.Status == http.StatusConflict) {
		return
	}
	outErr.printf("WARNING: failed to cancel pairing session on server (%v); the pairing code may remain valid until it expires (up to 120s).\n", err)
}

func warnKeySent(outErr *pairStderr) {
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
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
