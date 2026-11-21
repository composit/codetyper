// Package policy decides permission prompts that reach the relay from the
// step's own allow rules, so an agent is not held up by a question the
// workflow already answered. Claude Code applies rules like Bash(go *) to a
// whole command and refuses compound commands unless every part matches, so
// `go test ./...; echo done` arrives here even with Bash(go *) allowed.
//
// Shell commands are parsed, not pattern-matched, and the classifier fails
// closed: it allows a command only when it consists of simple commands joined
// by &&, ||, ; or |, with no background jobs, subshells, functions, loops,
// command or process substitution, and no redirection except 2>&1 and
// writes to /dev/null, and when every command word is covered by a rule or
// belongs to a small set of read-only utilities. Anything else is for the
// operator to decide.
package policy

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Rule is one permission rule in Claude Code's syntax: a bare tool name
// (Edit, mcp__codetyper__ask_user) or Bash(words *) / Bash(exact words).
type Rule struct {
	Tool  string
	Words []string
	Exact bool
}

// Policy is a set of rules.
type Policy struct {
	rules []Rule
}

var rulePattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\((.*)\))?$`)

// readOnly reports a command word allowed in any Bash step: it reads or
// prints and has no flag that runs a program or writes a file. Writers and
// executors (tee, sed, awk, find, env, xargs) are absent, and so are tools
// with such flags (rg --pre, sort --compress-program / -o, uniq's output
// operand); redirections are handled separately.
func readOnly(word string) bool {
	switch word {
	case "echo", "cat", "ls", "pwd",
		"head", "tail", "wc", "grep",
		"cut", "tr", "diff", "test", "[", "true", "false",
		"which", "type", "stat", "file", "date",
		"basename", "dirname", "realpath":
		return true
	default:
		return false
	}
}

// unsafeFlag reports an argument that turns a reading command into an
// executing or writing one (rg --pre, sort --compress-program, --output=,
// git diff --ext-diff / --textconv).
func unsafeFlag(arg string) bool {
	for _, prefix := range []string{"--pre", "--compress-program", "--output", "--ext-diff", "--textconv"} {
		if strings.HasPrefix(arg, prefix) {
			return true
		}
	}

	return false
}

// assignAllowed reports an environment assignment that cannot change what
// an allowed command executes: Go build knobs and locale, never PATH, LD_*,
// GIT_*, BASH_ENV or proxies.
func assignAllowed(name string) bool {
	switch name {
	case "GOFLAGS", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN", "GOWORK", "GOOS", "GOARCH", "CGO_ENABLED",
		"TMPDIR", "LANG", "LC_ALL", "TZ", "NO_COLOR", "TERM":
		return true
	default:
		return false
	}
}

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

	spec := strings.TrimSpace(m[2])
	if spec == "" {
		return r, true
	}

	prefix, wildcard := strings.CutSuffix(spec, "*")
	r.Words = strings.Fields(prefix)
	r.Exact = !wildcard

	if !r.Exact && !strings.HasSuffix(prefix, " ") && len(r.Words) > 0 && prefix != "" {
		// "git status*" and "git status *" both mean the words git, status;
		// a partial last word ("git sta*") never matches, which fails closed.
		if !strings.HasSuffix(prefix, r.Words[len(r.Words)-1]) {
			return Rule{}, false
		}
	}

	return r, true
}

// Allows reports whether the rules cover a tool call.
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

	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(in.Command), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}

	for _, st := range file.Stmts {
		if !p.stmtAllowed(st) {
			return false
		}
	}

	return true
}

func (p *Policy) toolAllowed(tool string) bool {
	for _, r := range p.rules {
		if r.Tool == tool && len(r.Words) == 0 && !r.Exact {
			return true
		}
	}

	return false
}

// stmtAllowed accepts a simple command, or a pipeline / && / || of them,
// each free of background execution and of redirections that write files.
func (p *Policy) stmtAllowed(st *syntax.Stmt) bool {
	if st.Background || st.Coprocess || st.Disown {
		return false
	}

	for _, r := range st.Redirs {
		if !redirectAllowed(r) {
			return false
		}
	}

	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		return p.callAllowed(c)
	case *syntax.BinaryCmd:
		return p.stmtAllowed(c.X) && p.stmtAllowed(c.Y)
	default:
		// Subshells, blocks, loops, conditionals, functions, case, arithmetic
		// commands: more than a first word can vouch for.
		return false
	}
}

// callAllowed checks one simple command: harmless assignments only, plain
// words only, no flag that executes or writes, and a command word that a
// rule or the read-only set covers.
func (p *Policy) callAllowed(c *syntax.CallExpr) bool {
	if !assignsAllowed(c.Assigns) {
		return false
	}

	words, ok := argWords(c.Args)
	if !ok {
		return false
	}

	if readOnly(words[0]) {
		return true
	}

	return p.wordsAllowed(words)
}

// assignsAllowed accepts only plain values for the allow-listed names.
func assignsAllowed(assigns []*syntax.Assign) bool {
	for _, a := range assigns {
		if a.Name == nil || !assignAllowed(a.Name.Value) || a.Append || a.Array != nil || a.Index != nil {
			return false
		}

		if a.Value != nil && !plainWord(a.Value) {
			return false
		}
	}

	return true
}

// argWords returns the literal text of plain arguments; the first must be a
// literal command word and none may be an executing or writing flag.
func argWords(args []*syntax.Word) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}

	words := make([]string, 0, len(args))

	for i, w := range args {
		if !plainWord(w) {
			return nil, false
		}

		lit := w.Lit()
		if (i == 0 && lit == "") || unsafeFlag(lit) {
			return nil, false
		}

		words = append(words, lit)
	}

	return words, true
}

func (p *Policy) wordsAllowed(words []string) bool {
	for _, r := range p.rules {
		if r.Tool != "Bash" {
			continue
		}

		switch {
		case len(r.Words) == 0 && !r.Exact:
			return true
		case r.Exact && len(words) == len(r.Words) && hasPrefix(words, r.Words):
			return true
		case !r.Exact && hasPrefix(words, r.Words):
			return true
		}
	}

	return false
}

func hasPrefix(words, prefix []string) bool {
	if len(words) < len(prefix) {
		return false
	}

	for i, w := range prefix {
		if words[i] != w {
			return false
		}
	}

	return true
}

// plainWord reports whether a word is made only of literals, quotes and
// simple parameter references ($?, ${TMPDIR}). Command and process
// substitution, arithmetic, brace and extended globs, and parameter
// operators (${x:-...}, ${x@P}, ${x/a/b}) are not plain.
func plainWord(w *syntax.Word) bool {
	if w == nil || len(w.Parts) == 0 {
		return false
	}

	for _, part := range w.Parts {
		if !plainPart(part) {
			return false
		}
	}

	return true
}

func plainPart(part syntax.WordPart) bool {
	switch x := part.(type) {
	case *syntax.Lit, *syntax.SglQuoted:
		return true
	case *syntax.DblQuoted:
		for _, q := range x.Parts {
			if !plainPart(q) {
				return false
			}
		}

		return true
	case *syntax.ParamExp:
		return simpleParam(x)
	default:
		return false
	}
}

// simpleParam accepts $NAME and ${NAME} only: no default, replacement,
// slicing, indexing, length, indirection or transformation operators.
func simpleParam(x *syntax.ParamExp) bool {
	if x.Exp != nil || x.Repl != nil || x.Index != nil || x.Slice != nil {
		return false
	}

	return !x.Excl && !x.Length && !x.Width && x.Names == 0
}

// redirectAllowed permits 2>&1-style fd duplication, input redirection and
// here-documents, and output only to /dev/null.
func redirectAllowed(r *syntax.Redirect) bool {
	switch r.Op {
	case syntax.DplOut, syntax.DplIn:
		return r.Word != nil && plainWord(r.Word)
	case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.RdrClob, syntax.AppAll:
		return r.Word != nil && r.Word.Lit() == "/dev/null"
	case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return r.Word == nil || plainWord(r.Word)
	case syntax.RdrInOut, syntax.AppClob, syntax.RdrAllClob, syntax.AppAllClob:
		return false
	default:
		return false
	}
}
