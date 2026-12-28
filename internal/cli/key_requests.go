package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
)

func newKeyRequestsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "requests",
		Short: "GET /v1/key-requests — list the tools that wait for your answer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := newClient(flags.Timeout).KeyRequests(cmd.Context())
			if err != nil {
				return err
			}
			return printJSON(out)
		},
	}
}

func newKeyDenyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "deny <code>",
		Short: "PUT /v1/key-requests/:id — refuse a tool that asks for a key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient(flags.Timeout)
			req, _, err := findKeyRequest(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			return c.KeyRequestAnswer(cmd.Context(), req.Id, api.KeyRequestAnswer{Decision: api.KeyRequestDeny})
		},
	}
}

func newKeyApproveCmd() *cobra.Command {
	var specs []string
	var yes bool
	answer := api.KeyRequestAnswer{Decision: api.KeyRequestAllow}
	cmd := &cobra.Command{
		Use:   "approve <code>",
		Short: "PUT /v1/key-requests/:id — allow a tool that asks for a key, and choose its spaces",
		Long: "Allow a tool that asks for a key. The code is the one the tool shows.\n" +
			"The command shows who asks and for what, asks which of your spaces the tool\n" +
			"gets, and asks to confirm. What you choose counts, not what the tool wants.\n" +
			"Spaces that the tool has used before come first.\n\n" +
			"In a script, name the spaces with the flags and add --yes. `any space query`\n" +
			"has their ids. With --yes and no space, a new key gets only the spaces the\n" +
			"tool creates itself.",
		Example: "  any key approve K7P4QX\n" +
			"  any key approve K7P4QX --yes --space <spaceId>=write:app:any-agents/team",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, spec := range specs {
				if err := addChosenSpec(&answer, spec); err != nil {
					return err
				}
			}
			ctx, c := cmd.Context(), newClient(flags.Timeout)
			req, list, err := findKeyRequest(ctx, c, args[0])
			if err != nil {
				return err
			}
			if !yes {
				ask := &keyPrompt{in: bufio.NewReader(cmd.InOrStdin()), out: cmd.ErrOrStderr(), list: list}
				ask.show(req)
				if len(specs) == 0 && answer.AllSpaces == "" {
					if err := ask.choose(req, &answer); err != nil {
						return err
					}
				}
				if err := ask.confirm(req, &answer); err != nil {
					return err
				}
			}
			if err := c.KeyRequestAnswer(ctx, req.Id, answer); err != nil {
				return err
			}
			if !yes {
				fmt.Fprintln(cmd.ErrOrStderr(), "Allowed. The tool collects the key itself.")
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&specs, "space", nil, "a space the tool gets: <spaceId>=read or <spaceId>=write, and :<bundle> of the request it is for (repeatable)")
	cmd.Flags().StringVar(&answer.AllSpaces, "all-spaces", "", "read or write: give every space, the ones to come too")
	cmd.Flags().BoolVar(&yes, "yes", false, "ask nothing: give what the flags say")
	return cmd
}

// findKeyRequest finds a waiting request by its code, in upper or lower case.
// The list it is from has the spaces to choose from.
func findKeyRequest(ctx context.Context, c *client.Client, code string) (req api.KeyRequest, list *api.KeyRequestListResponse, err error) {
	list, err = c.KeyRequests(ctx)
	if err != nil {
		return req, nil, err
	}
	i := slices.IndexFunc(list.Requests, func(r api.KeyRequest) bool { return strings.EqualFold(r.Code, code) })
	if i < 0 {
		return req, nil, fmt.Errorf("no request with code %s waits: it may have ended, so let the tool ask again. `any key requests` lists those that wait", code)
	}
	return list.Requests[i], list, nil
}

// addChosenSpec reads one --space: <spaceId>=<access>[:<bundle>].
func addChosenSpec(answer *api.KeyRequestAnswer, spec string) error {
	id, rest, _ := strings.Cut(spec, "=")
	access, bundle, _ := strings.Cut(rest, ":")
	if access != api.KeyAccessRead && access != api.KeyAccessWrite {
		return fmt.Errorf("--space %s: say what the tool may do there, %s=read or %s=write", spec, id, id)
	}
	addChosen(answer, api.KeySpace{SpaceId: id, Access: access}, bundle)
	return nil
}

// addChosen adds a space for a use, which may be empty. A space chosen twice
// is one entry, with write if either choice has it.
func addChosen(answer *api.KeyRequestAnswer, sp api.KeySpace, bundle string) {
	i := slices.IndexFunc(answer.Spaces, func(other api.ChosenSpace) bool { return other.SpaceId == sp.SpaceId })
	if i < 0 {
		i = len(answer.Spaces)
		answer.Spaces = append(answer.Spaces, api.ChosenSpace{KeySpace: sp})
	}
	chosen := &answer.Spaces[i]
	if sp.Access == api.KeyAccessWrite {
		chosen.Access = sp.Access
	}
	if bundle != "" && !slices.Contains(chosen.Bundles, bundle) {
		chosen.Bundles = append(chosen.Bundles, bundle)
	}
}

// keyPrompt asks the user on the terminal. It writes to stderr: stdout is for
// replies of the server.
type keyPrompt struct {
	in   *bufio.Reader
	out  io.Writer
	list *api.KeyRequestListResponse
}

var errNoAnswer = errors.New("no answer on the terminal; in a script, name the spaces with --space or --all-spaces and add --yes")

func (p *keyPrompt) line(question string) (string, error) {
	fmt.Fprint(p.out, question)
	line, err := p.in.ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(p.out)
		return "", errNoAnswer
	}
	return strings.TrimSpace(line), nil
}

func (p *keyPrompt) show(req api.KeyRequest) {
	what := "a key"
	if req.KeyId != "" {
		what = "more spaces for its key " + req.KeyId
	}
	fmt.Fprintf(p.out, "%q (%s) asks for %s, with code %s.\n", req.Name, req.App, what, req.Code)
	fmt.Fprintln(p.out, "The tool chose this name itself and nobody has verified it. Go on only if you\nstarted the tool and it shows the same code.")
	if len(req.Wanted) > 0 {
		fmt.Fprintln(p.out, "\nIt wants a space for:")
		for _, want := range req.Wanted {
			fmt.Fprintf(p.out, "  - %q, to %s (%s)\n", want.Title, accessWords(want.Access), want.Bundle)
		}
	}
}

// choose asks for the spaces of each use, or once when the tool wants none.
func (p *keyPrompt) choose(req api.KeyRequest, answer *api.KeyRequestAnswer) error {
	spaces := p.list.Spaces
	p.showSpaces(req.App)
	if len(spaces) == 0 {
		return nil
	}
	fmt.Fprintln(p.out, "Answer with their numbers, as in \"1 3\". \"1=read\" lets the tool only read there,\n"+
		"\"1=write\" also write. Enter takes what is in the brackets, \"none\" gives none.")
	uses := req.Wanted
	if len(uses) == 0 {
		uses = []api.WantedSpace{{Title: "the tool", Access: api.KeyAccessRead}}
	}
	for _, use := range uses {
		offered := preselected(use.Bundle, spaces)
		for {
			line, err := p.line(fmt.Sprintf("Spaces for %q, to %s [%s]: ", use.Title, accessWords(use.Access), cmp.Or(offered, noSpaces)))
			if err != nil {
				return err
			}
			picked, err := pickSpaces(cmp.Or(line, offered), spaces, use.Access)
			if err != nil {
				fmt.Fprintln(p.out, err)
				continue
			}
			for _, sp := range picked {
				addChosen(answer, sp, use.Bundle)
			}
			break
		}
	}
	return nil
}

// showSpaces numbers the spaces, those that carry a mark of the app first.
func (p *keyPrompt) showSpaces(app string) {
	marks := map[string]string{}
	for _, sp := range p.list.Spaces {
		for _, id := range sp.Bundles {
			if strings.HasPrefix(id, "app:"+app+"/") {
				marks[sp.SpaceId] += " " + id
			}
		}
	}
	rank := func(sp api.SpaceMarks) int { return min(len(marks[sp.SpaceId]), 1) } // 1 when marked
	slices.SortStableFunc(p.list.Spaces, func(a, b api.SpaceMarks) int { return rank(b) - rank(a) })
	if len(p.list.Spaces) > 0 {
		fmt.Fprintln(p.out, "\nYour spaces:")
	}
	for i, sp := range p.list.Spaces {
		note := ""
		if ids := marks[sp.SpaceId]; ids != "" {
			note = "  marked" + ids
		}
		if sp.Shared != nil && *sp.Shared {
			note += "  (others are in it)"
		}
		fmt.Fprintf(p.out, "  %d  %q  %s%s\n", i+1, sp.Name, sp.SpaceId, note)
	}
	if len(marks) > 0 {
		fmt.Fprintf(p.out, "A tool that calls itself %s has used the marked ones before.\n", app)
	}
	if p.list.Syncing {
		fmt.Fprintln(p.out, "Your spaces are still syncing: more of them may come, be marked, or have others in them.")
	}
}

func (p *keyPrompt) confirm(req api.KeyRequest, answer *api.KeyRequestAnswer) error {
	fmt.Fprintf(p.out, "\n%q gets:\n", req.Name)
	if answer.AllSpaces != "" {
		fmt.Fprintf(p.out, "  - every space, also those to come, to %s\n", accessWords(answer.AllSpaces))
	}
	for _, sp := range answer.Spaces {
		space := sp.SpaceId
		if i := slices.IndexFunc(p.list.Spaces, func(own api.SpaceMarks) bool { return own.SpaceId == space }); i >= 0 {
			space = fmt.Sprintf("%q %s", p.list.Spaces[i].Name, space)
		}
		fmt.Fprintf(p.out, "  - %s, to %s\n", space, accessWords(sp.Access))
	}
	if req.KeyId != "" {
		fmt.Fprintln(p.out, "  - the rest of what its key opens")
	}
	fmt.Fprintln(p.out, "  - the spaces it creates itself")
	line, err := p.line("Allow? [y/N] ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(line, "y") && !strings.EqualFold(line, "yes") {
		return fmt.Errorf("nothing allowed, and the request still waits: `any key deny %s` refuses it", req.Code)
	}
	return nil
}

func accessWords(access string) string {
	if access == api.KeyAccessWrite {
		return "read and write"
	}
	return access
}

// preselected has the numbers of the spaces to suggest for a use: marked for
// it, and known to have nobody else in them who may have set the mark.
func preselected(bundle string, spaces []api.SpaceMarks) string {
	var out []string
	for i, sp := range spaces {
		if slices.Contains(sp.Bundles, bundle) && sp.Shared != nil && !*sp.Shared {
			out = append(out, strconv.Itoa(i+1))
		}
	}
	return strings.Join(out, " ")
}

const noSpaces = "none"

// pickSpaces reads an answer such as "1 3=read".
func pickSpaces(line string, spaces []api.SpaceMarks, access string) ([]api.KeySpace, error) {
	if strings.EqualFold(line, noSpaces) {
		return nil, nil
	}
	var out []api.KeySpace
	for _, word := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == ',' }) {
		number, level, given := strings.Cut(word, "=")
		if !given {
			level = access
		}
		n, err := strconv.Atoi(number)
		if err != nil || n < 1 || n > len(spaces) || level != api.KeyAccessRead && level != api.KeyAccessWrite {
			return nil, fmt.Errorf("%q is not the number of a space, with =read or =write or without", word)
		}
		out = append(out, api.KeySpace{SpaceId: spaces[n-1].SpaceId, Access: level})
	}
	return out, nil
}
