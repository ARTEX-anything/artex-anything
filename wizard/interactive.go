package wizard

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"gopkg.in/yaml.v3"
)

// RunInteractive conducts the questionnaire over a plain-text line protocol
// (no TUI dependencies) and returns the collected Answers. Fully
// deterministic: tests drive it by scripting lines into in.
//
// Protocol: each question prints its prompt followed by "> "; type "?" for
// help; an empty line applies the question's default when one exists;
// "back" is deliberately unsupported (skip — the final edit path covers
// corrections). Loops (entities/tools/fields/variables) add one item per
// round; an empty name finishes the loop (the very first empty line accepts
// the loop's default, e.g. the starter entity).
//
// At the end the collected Answers are rendered as YAML and the user is
// asked "Generate pack from these answers? [y/N/edit]" — edit saves the
// YAML to a temp file, opens $EDITOR when set (otherwise just names the
// path), waits for Enter, and reloads.
func RunInteractive(in io.Reader, out io.Writer) (*Answers, error) {
	return runInteractive(in, out, true)
}

// RunInteractiveNoConfirm conducts the questionnaire but skips the final
// generate confirmation (the -yes command-line path). Validation still
// runs; invalid answers abort with the problem list.
func RunInteractiveNoConfirm(in io.Reader, out io.Writer) (*Answers, error) {
	return runInteractive(in, out, false)
}

func runInteractive(in io.Reader, out io.Writer, confirm bool) (*Answers, error) {
	s := &session{
		sc:  bufio.NewScanner(in),
		out: out,
		a:   &Answers{APIVersion: SurveyAPIVersion, Domain: DomainAnswers{Language: "en"}},
	}
	fmt.Fprintln(out, "ARTEX-anything setup wizard — answer each prompt; empty line accepts the default; '?' shows help.")
	for _, q := range Questions() {
		if q.When != nil && !q.When(s.a) {
			continue
		}
		if err := s.ask(q); err != nil {
			return nil, err
		}
	}
	return s.finalize(confirm)
}

// session carries the input/output streams and the answers being built.
type session struct {
	sc  *bufio.Scanner
	out io.Writer
	a   *Answers
}

// readLine reads one raw input line; the stream ending early is an error,
// never a silent accept (a scripted or piped session must be complete).
func (s *session) readLine() (string, error) {
	if !s.sc.Scan() {
		err := s.sc.Err()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return "", fmt.Errorf("wizard: reading input: %w", err)
	}
	return s.sc.Text(), nil
}

// readAnswered prints prompt then reads a line, handling "?" (help) and
// returning the trimmed input.
func (s *session) readAnswered(q Question, prompt string) (string, error) {
	for {
		fmt.Fprintf(s.out, "%s\n> ", prompt)
		line, err := s.readLine()
		if err != nil {
			return "", err
		}
		v := strings.TrimSpace(line)
		if v == "?" {
			if q.Help != "" {
				fmt.Fprintf(s.out, "\n  help: %s\n\n", q.Help)
				continue
			}
			fmt.Fprintln(s.out, "  (no help for this question)")
			continue
		}
		return v, nil
	}
}

// promptWithHelp renders the displayed prompt, noting help availability.
func promptWithHelp(q Question) string {
	if q.Help != "" {
		return q.Prompt + "  (? for help)"
	}
	return q.Prompt
}

// ask dispatches one question by type and stores the answer.
func (s *session) ask(q Question) error {
	switch q.Type {
	case TypeString:
		v, err := s.askString(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeBool:
		v, err := s.askBool(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeInt:
		v, err := s.askInt(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeChoice:
		v, err := s.askChoice(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeStringList:
		v, err := s.askStringList(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeMultiChoice:
		v, err := s.askMultiChoice(q)
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeEntityList:
		v, err := askStructList(s, q, entitySpec())
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeFieldList:
		v, err := askStructList(s, q, fieldSpec())
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeToolList:
		v, err := askStructList(s, q, toolSpec())
		if err != nil {
			return err
		}
		return s.apply(q, v)
	case TypeVarList:
		v, err := askStructList(s, q, variableSpec())
		if err != nil {
			return err
		}
		return s.apply(q, v)
	default:
		return fmt.Errorf("wizard: question %q has unknown type %q", q.ID, q.Type)
	}
}

// apply stores a top-level answer by its Answers path. Unknown IDs are a
// programming error in Questions(), not a runtime condition.
func (s *session) apply(q Question, v any) error {
	switch q.ID {
	case "domain.name":
		s.a.Domain.Name = v.(string)
	case "domain.description":
		s.a.Domain.Description = v.(string)
	case "domain.keywords":
		s.a.Domain.Keywords = v.([]string)
	case "domain.language":
		s.a.Domain.Language = v.(string)
	case "entities":
		s.a.Entities = v.([]EntityAnswers)
	case "finding.extraFields":
		s.a.Finding.ExtraFields = v.([]FieldAnswer)
	case "goal.proverKind":
		s.a.Goal.ProverKind = v.(string)
	case "goal.command":
		s.a.Goal.Command = v.([]string)
	case "goal.passWhen":
		s.a.Goal.PassWhen = v.(string)
	case "goal.format":
		s.a.Goal.Format = v.(string)
	case "goal.baseline":
		s.a.Goal.Baseline = v.(bool)
	case "goal.proverName":
		s.a.Goal.ProverName = v.(string)
	case "goal.autoProve":
		s.a.Goal.AutoProve = v.(bool)
	case "tools":
		s.a.Tools = v.([]ToolAnswers)
	case "guard.denyPatterns":
		s.a.Guard.DenyPatterns = v.([]string)
	case "guard.askPatterns":
		s.a.Guard.AskPatterns = v.([]string)
	case "tuning.workers":
		s.a.Tuning.Workers = v.(int)
	case "tuning.debounceMs":
		s.a.Tuning.DebounceMs = v.(int)
	case "tuning.heartbeatSeconds":
		s.a.Tuning.HeartbeatSeconds = v.(int)
	case "variables":
		s.a.Variables = v.([]VariableAnswer)
	default:
		return fmt.Errorf("wizard: no Answers field mapped for question id %q", q.ID)
	}
	return nil
}

// --- scalar prompts ---------------------------------------------------------

func (s *session) askString(q Question) (string, error) {
	for {
		v, err := s.readAnswered(q, promptWithHelp(q))
		if err != nil {
			return "", err
		}
		if v == "" {
			if d, ok := q.Default.(string); ok {
				return d, nil
			}
			if q.Required {
				fmt.Fprintln(s.out, "  a value is required")
				continue
			}
			return "", nil
		}
		if q.Validate != nil {
			if err := q.Validate(v); err != nil {
				fmt.Fprintf(s.out, "  invalid: %v\n", err)
				continue
			}
		}
		return v, nil
	}
}

func (s *session) askBool(q Question) (bool, error) {
	prompt := q.Prompt + " [y/n]"
	if d, ok := q.Default.(bool); ok {
		if d {
			prompt += " (default: yes)"
		} else {
			prompt += " (default: no)"
		}
	}
	for {
		v, err := s.readAnswered(q, prompt)
		if err != nil {
			return false, err
		}
		if v == "" {
			if d, ok := q.Default.(bool); ok {
				return d, nil
			}
			return false, nil
		}
		switch strings.ToLower(v) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(s.out, "  answer y or n")
	}
}

func (s *session) askInt(q Question) (int, error) {
	for {
		v, err := s.readAnswered(q, promptWithHelp(q))
		if err != nil {
			return 0, err
		}
		if v == "" {
			if d, ok := q.Default.(int); ok {
				return d, nil
			}
			return 0, nil
		}
		n, err := parseInt(v)
		if err != nil {
			fmt.Fprintf(s.out, "  not a number: %q\n", v)
			continue
		}
		if q.Validate != nil {
			if verr := q.Validate(v); verr != nil {
				fmt.Fprintf(s.out, "  invalid: %v\n", verr)
				continue
			}
		}
		return n, nil
	}
}

func (s *session) askChoice(q Question) (string, error) {
	prompt := q.Prompt + "  [" + strings.Join(q.Choices, "|") + "]"
	if d, ok := q.Default.(string); ok && d != "" {
		prompt += " (default: " + d + ")"
	}
	for {
		v, err := s.readAnswered(q, prompt)
		if err != nil {
			return "", err
		}
		if v == "" {
			if d, ok := q.Default.(string); ok {
				return d, nil
			}
			fmt.Fprintln(s.out, "  a value is required; choose one of: "+strings.Join(q.Choices, "|"))
			continue
		}
		if contains(q.Choices, v) {
			return v, nil
		}
		fmt.Fprintf(s.out, "  choose one of: %s\n", strings.Join(q.Choices, "|"))
	}
}

// splitList splits a comma-separated answer line into trimmed, non-empty
// elements. (An element containing a comma can be escaped as \, — rarely
// needed for regex guard patterns; prefer character classes there.)
func splitList(line string) []string {
	var out []string
	for _, part := range strings.Split(line, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (s *session) askStringList(q Question) ([]string, error) {
	for {
		v, err := s.readAnswered(q, promptWithHelp(q))
		if err != nil {
			return nil, err
		}
		if v == "" {
			if d, ok := q.Default.([]string); ok && len(d) > 0 {
				return d, nil
			}
			if q.Required {
				fmt.Fprintln(s.out, "  a value is required")
				continue
			}
			return nil, nil
		}
		items := splitList(v)
		if q.Validate != nil {
			bad := false
			for _, item := range items {
				if err := q.Validate(item); err != nil {
					fmt.Fprintf(s.out, "  invalid element %q: %v\n", item, err)
					bad = true
				}
			}
			if bad {
				continue
			}
		}
		return items, nil
	}
}

func (s *session) askMultiChoice(q Question) ([]string, error) {
	prompt := q.Prompt + "  [comma-separated subset of " + strings.Join(q.Choices, "|") + "]"
	for {
		v, err := s.readAnswered(q, prompt)
		if err != nil {
			return nil, err
		}
		if v == "" {
			if q.Required {
				fmt.Fprintln(s.out, "  a value is required; choose at least one of: "+strings.Join(q.Choices, "|"))
				continue
			}
			return nil, nil
		}
		items := splitList(v)
		bad := false
		for _, item := range items {
			if !contains(q.Choices, item) {
				fmt.Fprintf(s.out, "  %q is not one of: %s\n", item, strings.Join(q.Choices, "|"))
				bad = true
			}
		}
		if bad {
			continue
		}
		return items, nil
	}
}

// confirm asks a yes/no side question outside the main flow.
func (s *session) confirm(prompt string) (bool, error) {
	fmt.Fprintf(s.out, "%s [y/N] > ", prompt)
	line, err := s.readLine()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// --- struct-list loops -------------------------------------------------------

// structListSpec parameterizes one add-an-item loop: how the entry line is
// validated, how the remaining fields are asked, and what warning (if any)
// the completed item triggers.
type structListSpec[T any] struct {
	// fill asks all fields except the entry name and stores them in item.
	fill func(s *session, item *T) error
	// warn returns a human-readable warning for a completed item; "" = none.
	warn func(item T) string
	// defaults returns the accepted-blindly default items (nil = none).
	defaults func() []T
	// requiredMsg: when non-empty, the loop demands at least one item (an
	// empty first entry shows the message and re-asks). Empty means the
	// loop may end with zero items (e.g. optional tools).
	requiredMsg string
}

// askStructList runs the loop. The entry line (an item name) is validated
// with the element question named "name"; an empty entry finishes the loop
// (accepting defaults when nothing was entered yet). A free function rather
// than a method: Go does not allow methods to declare their own type
// parameters.
func askStructList[T any](s *session, q Question, spec structListSpec[T]) ([]T, error) {
	nameQ, err := fieldByID(q, "name")
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(s.out, promptWithHelp(q))
	var out []T
	for {
		name, err := s.readAnswered(nameQ, nameQ.Prompt)
		if err != nil {
			return nil, err
		}
		if name == "" {
			if len(out) == 0 && spec.defaults != nil {
				out = spec.defaults()
				if len(out) > 0 {
					fmt.Fprintf(s.out, "  (accepted default: %d item(s); review them in the YAML below)\n", len(out))
				}
				break
			}
			if len(out) == 0 && spec.requiredMsg != "" {
				fmt.Fprintln(s.out, "  "+spec.requiredMsg)
				continue
			}
			break
		}
		if nameQ.Validate != nil {
			if verr := nameQ.Validate(name); verr != nil {
				fmt.Fprintf(s.out, "  invalid: %v\n", verr)
				continue
			}
		}
		var item T
		if err := spec.fill(s, &item); err != nil {
			return nil, err
		}
		// Store the (already validated) entry name into item's name field.
		if err := setStructName(&item, name); err != nil {
			return nil, err
		}
		if spec.warn != nil {
			if msg := spec.warn(item); msg != "" {
				fmt.Fprintf(s.out, "  warning: %s\n", msg)
				keep, err := s.confirm("Keep this entry anyway (it will fail validation)?")
				if err != nil {
					return nil, err
				}
				if !keep {
					continue
				}
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func entitySpec() structListSpec[EntityAnswers] {
	return structListSpec[EntityAnswers]{
		fill: func(s *session, e *EntityAnswers) error {
			qs := loopFields(TypeEntityList)
			var err error
			if e.Label, err = s.askString(mustField(qs, "label")); err != nil {
				return err
			}
			if e.Description, err = s.askString(mustField(qs, "description")); err != nil {
				return err
			}
			if e.DedupKey, err = s.askStringList(mustField(qs, "dedupKey")); err != nil {
				return err
			}
			if e.SoftIdentity, err = s.askBool(mustField(qs, "softIdentity")); err != nil {
				return err
			}
			if e.Parents, err = s.askStringList(mustField(qs, "parents")); err != nil {
				return err
			}
			return nil
		},
		warn: func(e EntityAnswers) string {
			if len(e.DedupKey) == 0 && !e.SoftIdentity {
				return "entity " + e.Name + " has no dedupKey and no softIdentity — duplicates will be rejected by the pack validator"
			}
			return ""
		},
		defaults:    starterEntities,
		requiredMsg: "at least one entity type is required",
	}
}

func fieldSpec() structListSpec[FieldAnswer] {
	return structListSpec[FieldAnswer]{
		fill: func(s *session, f *FieldAnswer) error {
			qs := loopFields(TypeFieldList)
			var err error
			if f.Type, err = s.askChoice(mustField(qs, "type")); err != nil {
				return err
			}
			if f.Required, err = s.askBool(mustField(qs, "required")); err != nil {
				return err
			}
			if f.Description, err = s.askString(mustField(qs, "description")); err != nil {
				return err
			}
			return nil
		},
		requiredMsg: "",
	}
}

func toolSpec() structListSpec[ToolAnswers] {
	return structListSpec[ToolAnswers]{
		fill: func(s *session, t *ToolAnswers) error {
			qs := loopFields(TypeToolList)
			var err error
			if t.Description, err = s.askString(mustField(qs, "description")); err != nil {
				return err
			}
			if t.Command, err = s.askStringList(mustField(qs, "command")); err != nil {
				return err
			}
			if t.Roles, err = s.askMultiChoice(mustField(qs, "roles")); err != nil {
				return err
			}
			if t.OutputFormat, err = s.askChoice(mustField(qs, "outputFormat")); err != nil {
				return err
			}
			if t.TimeoutSec, err = s.askInt(mustField(qs, "timeoutSec")); err != nil {
				return err
			}
			return nil
		},
		requiredMsg: "",
	}
}

func variableSpec() structListSpec[VariableAnswer] {
	return structListSpec[VariableAnswer]{
		fill: func(s *session, v *VariableAnswer) error {
			qs := loopFields(TypeVarList)
			var err error
			if v.Description, err = s.askString(mustField(qs, "description")); err != nil {
				return err
			}
			if v.Secret, err = s.askBool(mustField(qs, "secret")); err != nil {
				return err
			}
			if v.Required, err = s.askBool(mustField(qs, "required")); err != nil {
				return err
			}
			return nil
		},
		warn: func(v VariableAnswer) string {
			if !v.Secret && !v.Required {
				return "variable " + v.Name + " is neither secret nor required — it can never resolve"
			}
			return ""
		},
		requiredMsg: "",
	}
}

// loopQuestionsByType returns the element questions for a loop type.
func loopFields(t string) []Question {
	for _, q := range Questions() {
		if q.Type == t {
			return q.Fields
		}
	}
	return nil
}

// mustField fetches an element question from a loop's field list.
func mustField(fields []Question, id string) Question {
	for _, f := range fields {
		if f.ID == id {
			return f
		}
	}
	panic("wizard: loop has no element question " + id) // static configuration error
}

// setStructName stores the loop-entry name into the item's Name field.
func setStructName(item any, name string) error {
	switch t := item.(type) {
	case *EntityAnswers:
		t.Name = name
	case *FieldAnswer:
		t.Name = name
	case *ToolAnswers:
		t.Name = name
	case *VariableAnswer:
		t.Name = name
	default:
		return fmt.Errorf("wizard: unsupported list item type %T", item)
	}
	return nil
}

// --- finalize ----------------------------------------------------------------

// finalize renders the answers as YAML and runs the generate/edit/reject
// loop. With confirm=false it validates and returns directly.
func (s *session) finalize(confirm bool) (*Answers, error) {
	for {
		raw, err := yaml.Marshal(s.a)
		if err != nil {
			return nil, fmt.Errorf("wizard: rendering answers: %w", err)
		}
		fmt.Fprintf(s.out, "\nCollected answers:\n\n%s\n", raw)

		if !confirm {
			if problems := ValidateAnswers(s.a); len(problems) > 0 {
				return nil, errors.New("wizard: answers are invalid:\n" + strings.Join(problems, "\n"))
			}
			return s.a, nil
		}

		fmt.Fprint(s.out, "Generate pack from these answers? [y/N/edit] ")
		line, err := s.readLine()
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			if problems := ValidateAnswers(s.a); len(problems) > 0 {
				fmt.Fprintln(s.out, "The answers have problems that would produce an invalid pack:")
				for _, p := range problems {
					fmt.Fprintln(s.out, "  - "+p)
				}
				fmt.Fprintln(s.out, "Fix them (via edit) or answer differently.")
				continue
			}
			return s.a, nil
		case "", "n", "no":
			return nil, ErrAborted
		case "edit":
			reloaded, err := s.editAnswers()
			if err != nil {
				fmt.Fprintf(s.out, "  edit failed: %v\n", err)
				continue
			}
			s.a = reloaded
		default:
			fmt.Fprintln(s.out, "  answer y, n, or edit")
		}
	}
}

// editAnswers persists the answers to a temp YAML file, opens $EDITOR when
// set (otherwise the user edits by hand while this waits), waits for Enter,
// reloads, and removes the temp file.
func (s *session) editAnswers() (*Answers, error) {
	f, err := os.CreateTemp("", "artex-answers-*.yaml")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	defer os.Remove(path)
	if err := SaveAnswers(s.a, path); err != nil {
		return nil, err
	}

	if editor := os.Getenv("EDITOR"); editor != "" {
		cmd := exec.Command(editor, path)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(s.out, "  could not run $EDITOR (%s): %v\n", editor, err)
		}
	}
	fmt.Fprintf(s.out, "Answers saved to %s — edit it now, then press Enter to reload.\n", path)
	if _, err := s.readLine(); err != nil {
		return nil, err
	}
	return LoadAnswers(path)
}
