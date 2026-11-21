// Package policy decides permission prompts that reach the relay from the
// step's own allow rules, so an agent is not held up by a question the
// workflow already answered. Claude Code applies rules like Bash(go *) to
// a whole command and refuses compound commands unless every segment
// matches; the factory applies the same rules per segment and lets the
// operator decide anything else.
package policy

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
)

// Rule is one permission rule in Claude Code's syntax: a bare tool name
// (Edit, mcp__codetyper__ask_user) or Bash(prefix *) / Bash(exact).
type Rule struct {
	Tool   string
	Prefix string
	Exact  bool
}

// Policy is a set of rules.
type Policy struct {
	rules []Rule
}

var (
	rulePattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\((.*)\))?$`)
	// segmentSplit separates shell command segments: &&, ||, ;, |, newlines.
	segmentSplit = regexp.MustCompile(`\|\||&&|;|\||\n`)
	// unsafeShell marks constructs whose effect cannot be read off the first
	// word: command substitution, backticks, process substitution, eval.
	unsafeShell = regexp.MustCompile("\\$\\(|`|<\\(|>\\(|\\beval\\b|\\bexec\\b|\\bsource\\b|\\bxargs\\b|\\bsh -c\\b|\\bbash -c\\b")
)

// Parse builds a Policy from rules; malformed rules are ignored.
func Parse(_ context.Context, rules []string) *Policy {
	p := &Policy{}

	for _, raw := range rules {
		if r, ok := parseRule(strings.TrimSpace(raw)); ok {
			p.rules = append(p.rules, r)
		}
	}

	return p
}

func parseRule(raw string) (Rule, bool) {
	m := rulePattern.FindStringSubmatch(raw)
	if m == nil {
		return Rule{}, false
	}

	r := Rule{Tool: m[1]}

	if m[2] == "" {
		return r, true
	}

	spec := strings.TrimSpace(m[2])
	if prefix, ok := strings.CutSuffix(spec, "*"); ok {
		r.Prefix = strings.TrimSpace(prefix)
	} else {
		r.Prefix = spec
		r.Exact = true
	}

	return r, true
}

// Allows reports whether the rules cover a tool call. For Bash the command
// is split into segments and every segment must match a rule; anything
// with shell constructs the first word cannot vouch for is not allowed.
func (p *Policy) Allows(_ context.Context, tool string, input json.RawMessage) bool {
	if tool != "Bash" {
		return p.toolAllowed(tool)
	}

	var in struct {
		Command string `json:"command"`
	}

	if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Command) == "" {
		return false
	}

	if unsafeShell.MatchString(in.Command) {
		return false
	}

	for _, seg := range segmentSplit.Split(in.Command, -1) {
		seg = stripRedirections(strings.TrimSpace(seg))
		if seg == "" {
			continue
		}

		if !p.commandAllowed(seg) {
			return false
		}
	}

	return true
}

func (p *Policy) toolAllowed(tool string) bool {
	for _, r := range p.rules {
		if r.Tool == tool && r.Prefix == "" && !r.Exact {
			return true
		}
	}

	return false
}

func (p *Policy) commandAllowed(seg string) bool {
	for _, r := range p.rules {
		if r.Tool != "Bash" {
			continue
		}

		switch {
		case r.Prefix == "" && !r.Exact:
			return true
		case r.Exact:
			if seg == r.Prefix {
				return true
			}
		case seg == r.Prefix || strings.HasPrefix(seg, r.Prefix+" ") || strings.HasPrefix(seg, r.Prefix):
			// "go *" matches "go test" but also "gofmt" when the prefix has no
			// trailing space; Claude Code behaves the same way.
			return true
		}
	}

	return false
}

// stripRedirections drops trailing redirections such as 2>&1 or > out.txt
// so they do not hide the command word; leading env assignments are kept
// as part of the segment and therefore do not match a prefix.
func stripRedirections(seg string) string {
	fields := strings.Fields(seg)
	out := fields[:0]

	for i := 0; i < len(fields); i++ {
		if !isRedirection(fields[i]) {
			out = append(out, fields[i])

			continue
		}

		if bareRedirection(fields[i]) {
			i++ // skip the redirection target
		}
	}

	return strings.Join(out, " ")
}

func isRedirection(f string) bool {
	for _, p := range []string{">", "2>", "&>", "<"} {
		if strings.HasPrefix(f, p) {
			return true
		}
	}

	return false
}

// bareRedirection reports an operator whose target is the next word.
func bareRedirection(f string) bool {
	switch f {
	case ">", ">>", "2>", "<", "&>":
		return true
	default:
		return false
	}
}
