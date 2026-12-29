// Package codeshape shows the shape of code without the code: every name a
// person chose becomes a placeholder (v1, fn2, T3), and the text inside
// strings, comments and config values becomes "…". Keywords, numbers and
// punctuation are left, so the structure can still be read.
//
// A Shape is one piece of work over many lines: the same name gets the same
// placeholder on every line, and the Shape remembers the names and the text
// it took out. Those are what a rewrite of the same code by something less
// careful (a model) must not contain; Ban is the check for that.
//
// It reads one line at a time and knows no grammar, so a string or comment
// that runs over several lines is hidden only on the line where it opens.
//
// kai-server holds the same scanner for reviews whose diff it stores
// (kailab-control/internal/api/review_summary_command.go). The two are kept
// in step by the cases in testdata/shape_cases.json, which both test.
package codeshape

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Shape is the scanner's state over one piece of work.
type Shape struct {
	placeholders map[string]string
	counts       map[string]int
	literals     []string
	comments     []string
}

// New returns a Shape that has seen nothing.
func New() *Shape {
	return &Shape{placeholders: map[string]string{}, counts: map[string]int{}}
}

var (
	// proseExts are files that are text all the way through.
	proseExts = extSet(".md .mdx .txt .rst .adoc .csv .tsv .log")
	// hashExts are files whose comments start with "#".
	hashExts = extSet(`.py .rb .ex .exs .sh .bash .zsh .yml .yaml .toml .tf .tfvars .pl .r .env
		.ini .conf .properties .mk .dockerfile`)
	// dashExts are files whose comments start with "--".
	dashExts = extSet(".sql .lua .hs")
	// singleQuoteExts are files where '…' is a string. Elsewhere a single
	// quote is a character, a lifetime or an apostrophe, and is left.
	singleQuoteExts = extSet(`.py .rb .js .jsx .ts .tsx .mjs .cjs .php .sh .bash .zsh .sql .yml .yaml
		.toml .lua .pl .dart .vue .svelte .env .tf`)
	// valueExts are config files: "key: value" and "key = value" lines,
	// where the value is the part that may be somebody's secret.
	valueExts = extSet(".yml .yaml .toml .env .ini .conf .properties .tfvars .json")
	// plainValueRe is a config value that is not text: a number, a boolean,
	// nothing, or the start of a nested structure.
	plainValueRe = regexp.MustCompile(`(?i)^(?:|[-+]?[0-9][0-9_.,a-z%]*|true|false|yes|no|on|off|null|nil|none|~|[\[{|>&*!].*|"…",?|'…',?|[\]}],?)$`)
	// configLineRe splits a config line into its key and its value.
	configLineRe = regexp.MustCompile(`^(\s*(?:-\s+)?(?:export\s+)?[A-Za-z0-9_."'\-/]+\s*[:=]\s*)(.*)$`)
)

func extSet(exts string) map[string]bool {
	set := map[string]bool{}
	for _, ext := range strings.Fields(exts) {
		set[ext] = true
	}
	return set
}

// IsProse reports whether a file with this extension (".md") is text all the
// way through, so that no line of it has a shape to show.
func IsProse(ext string) bool { return proseExts[strings.ToLower(ext)] }

// Line is the shape of one line of a file with extension ext: its literal
// text hidden, then every name replaced.
func (shape *Shape) Line(line, ext string) string {
	hidden := shape.hideText(line, strings.ToLower(ext), true)
	return shape.replaceNames(hidden)
}

// hideText replaces the text a code line carries with "…": the inside of
// each string, the words of each comment and, in a config file, each value.
// With remember, what it takes out is kept for Ban.
func (shape *Shape) hideText(line, ext string, remember bool) string {
	keepLiteral := func(text string) {
		if text = strings.TrimSpace(text); remember && text != "" {
			shape.literals = append(shape.literals, text)
		}
	}
	keepComment := func(text string) {
		if text = strings.TrimSpace(text); remember && text != "" {
			shape.comments = append(shape.comments, text)
		}
	}
	finish := func(hidden string) string {
		value, done := hideConfigValue(hidden, ext)
		keepLiteral(value)
		return done
	}
	code := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(code)]
	hash, dash := hashExts[ext], dashExts[ext]
	slash := !hash && !dash
	// The middle of a block comment.
	if slash && strings.HasPrefix(code, "*") && !strings.HasPrefix(code, "*/") && (len(code) == 1 || code[1] == ' ') {
		if strings.TrimSpace(code[1:]) == "" {
			return line
		}
		keepComment(code[1:])
		return indent + "* …"
	}

	var out strings.Builder
	out.WriteString(indent)
	for i := 0; i < len(code); i++ {
		char, rest := code[i], code[i:]
		afterSpace := i == 0 || code[i-1] == ' ' || code[i-1] == '\t'
		switch {
		case char == '"' || char == '`' || char == '\'' && singleQuoteExts[ext]:
			end := closingQuote(code, i, ext)
			if end < 0 {
				if char == '\'' {
					out.WriteByte(char) // an apostrophe
					continue
				}
				// A string that runs past the line.
				if strings.TrimSpace(code[i+1:]) == "" {
					out.WriteByte(char)
				} else {
					keepLiteral(code[i+1:])
					out.WriteString(string(char) + "…")
				}
				return finish(out.String())
			}
			// A JSON or YAML key is a name, not text.
			isKey := valueExts[ext] && strings.HasPrefix(strings.TrimLeft(code[end+1:], " \t"), ":")
			if end == i+1 || isKey {
				out.WriteString(code[i : end+1])
			} else {
				keepLiteral(code[i+1 : end])
				out.WriteString(string(char) + "…" + string(char))
			}
			i = end
		case hash && char == '#' && afterSpace && !strings.HasPrefix(rest, "#!") && !strings.HasPrefix(rest, "#{"),
			dash && strings.HasPrefix(rest, "--") && afterSpace,
			slash && strings.HasPrefix(rest, "//") && (i == 0 || code[i-1] != ':'):
			marker := "#"
			if !hash {
				marker = rest[:2]
			}
			if strings.TrimSpace(strings.TrimLeft(rest, "#-/!")) == "" {
				out.WriteString(rest)
			} else {
				keepComment(strings.TrimLeft(rest, "#-/! "))
				out.WriteString(marker + " …")
			}
			return finish(out.String())
		case slash && strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				keepComment(rest[2:])
				out.WriteString("/* …")
				return finish(out.String())
			}
			keepComment(rest[2 : 2+end])
			out.WriteString("/* … */")
			i += end + 3
		default:
			out.WriteByte(char)
		}
	}
	return finish(out.String())
}

// closingQuote is the index of the quote that closes the string opened at
// code[open], or -1 when the line ends first.
func closingQuote(code string, open int, ext string) int {
	quote := code[open]
	for i := open + 1; i < len(code); i++ {
		if code[i] == '\\' && !(ext == ".go" && quote == '`') {
			i++
			continue
		}
		if code[i] == quote {
			return i
		}
	}
	return -1
}

// hideConfigValue hides the value of a config line that is still text after
// its strings and comments were handled: "host: db.internal" in YAML. It
// returns the value it took out, "" when it took none.
func hideConfigValue(line, ext string) (value, hidden string) {
	if !valueExts[ext] || ext == ".json" {
		return "", line
	}
	parts := configLineRe.FindStringSubmatch(line)
	if parts == nil {
		return "", line
	}
	value, comment := parts[2], ""
	if at := strings.Index(value, " # …"); at >= 0 {
		value, comment = value[:at], value[at:]
	}
	if plainValueRe.MatchString(strings.TrimSpace(value)) {
		return "", line
	}
	return strings.TrimSpace(value), parts[1] + "…" + comment
}

// keywords are words that are part of a language, not a name somebody
// chose: keywords, and the built-in types and values a reader needs to follow
// the code. It is one list for every language, so a variable that happens to
// be called "type" or "end" is left as it is.
var keywords = wordSet(`
	if else elif elsif unless for foreach while do loop until break continue return yield goto switch case default
	match when then end begin rescue ensure try catch except finally throw throws raise defer go select chan range
	func function fn def fun lambda class struct interface enum trait impl type typedef union record object module
	namespace package import export from use using include require extern crate mod as in is of not and or with
	new delete del sizeof typeof instanceof await async static const let var val mut final abstract virtual override
	public private protected internal pub readonly volatile inline unsafe where extends implements super self this
	pass global nonlocal assert void int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 uintptr float
	float32 float64 double long short char byte rune bool boolean string str bytes any error map list dict set
	tuple array vec option some none nil null undefined true false True False None iota len cap make append
	print println printf panic recover constructor get declare keyof never unknown number bigint symbol
	i8 i16 i32 i64 u8 u16 u32 u64 usize isize f32 f64 dyn ref move box
	SELECT FROM WHERE INSERT INTO VALUES UPDATE SET DELETE JOIN LEFT RIGHT INNER OUTER ON GROUP BY ORDER HAVING
	LIMIT OFFSET AND OR NOT NULL AS IN IS LIKE CREATE TABLE INDEX ALTER DROP PRIMARY KEY UNIQUE DISTINCT UNION ALL
	EXISTS BETWEEN CASE WHEN THEN ELSE END ASC DESC COUNT SUM MIN MAX AVG`)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// placeholder is the stand-in for a name. Its letters say what kind of name
// it was when first seen: fn for something called, T for a capitalized name,
// C for an all-capitals one, v for the rest.
func (shape *Shape) placeholder(name string, called bool) string {
	if known, ok := shape.placeholders[name]; ok {
		return known
	}
	prefix := "v"
	first := rune(name[0])
	switch {
	case called:
		prefix = "fn"
	case first >= 'A' && first <= 'Z' && strings.ToUpper(name) != name:
		prefix = "T"
	case first >= 'A' && first <= 'Z' && len(name) > 1:
		prefix = "C"
	}
	shape.counts[prefix]++
	made := prefix + strconv.Itoa(shape.counts[prefix])
	shape.placeholders[name] = made
	return made
}

func nameStart(char rune) bool { return char == '_' || unicode.IsLetter(char) }
func namePart(char rune) bool  { return nameStart(char) || unicode.IsDigit(char) }

// replaceNames replaces every name in a line of code with its placeholder.
// Keywords, numbers and punctuation are left; so is a one-letter character
// literal.
func (shape *Shape) replaceNames(code string) string {
	chars := []rune(code)
	var out strings.Builder
	for i := 0; i < len(chars); {
		switch {
		case unicode.IsDigit(chars[i]):
			// A number, with its base prefix, separators and unit: 0x1F, 1_000, 10ms, 1.5.
			end := i
			for end < len(chars) && (namePart(chars[end]) || chars[end] == '.' && end+1 < len(chars) && unicode.IsDigit(chars[end+1])) {
				end++
			}
			out.WriteString(string(chars[i:end]))
			i = end
		case nameStart(chars[i]):
			end := i
			for end < len(chars) && namePart(chars[end]) {
				end++
			}
			word := string(chars[i:end])
			next := end
			for next < len(chars) && (chars[next] == ' ' || chars[next] == '\t') {
				next++
			}
			charLiteral := end-i == 1 && i > 0 && chars[i-1] == '\'' && end < len(chars) && chars[end] == '\''
			if keywords[word] || charLiteral || word == "_" {
				out.WriteString(word)
			} else {
				out.WriteString(shape.placeholder(word, next < len(chars) && chars[next] == '('))
			}
			i = end
		default:
			out.WriteRune(chars[i])
			i++
		}
	}
	return out.String()
}

var (
	// prosePathRe is a code span that is a file, not code: "charge.go",
	// "internal/billing/charge.go:15-20".
	prosePathRe = regexp.MustCompile(`^[\w./\-]+\.([A-Za-z0-9]{1,6})(:\d+(?:[-,]\d+)*)?$`)
	// proseChainRe is a name in a sentence, with what it is qualified by.
	proseChainRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*`)
	// compoundNameRe is a name no sentence would hold as a word: handleEvent,
	// max_retries, HTTPClient2.
	compoundNameRe = regexp.MustCompile(`[a-z0-9][A-Z]|[A-Za-z0-9]_[A-Za-z0-9]|^_|[A-Z]{2}[a-z]`)
	// fileExts are extensions that make a dotted code span a file name.
	fileExts = wordSet(`go ts tsx js jsx mjs cjs py rb java kt cs swift php scala ex exs rs c h cc cpp hpp m mm
		md mdx txt yml yaml json toml sql sh bash proto tf html css scss vue svelte lua dart xml gradle lock mod sum env ini conf`)
)

// Prose gives a sentence about the code the placeholders its lines got.
//
// Inside a code span (`…`) everything is code, so string and comment text
// is hidden and every name is replaced, as in Line; a span that is a file
// path is left. Outside one, the text is a sentence, and a word of it is
// replaced only when it is certainly a name: one a line or a code span
// already gave a placeholder, and either compound (handleEvent, max_retries)
// or qualified by other such names (client.Post). "Charge" at the start of a
// sentence is left.
func (shape *Shape) Prose(text string) string {
	parts := strings.Split(text, "`")
	for i, part := range parts {
		if i%2 == 1 && i < len(parts)-1 {
			if path := prosePathRe.FindStringSubmatch(part); path != nil && (strings.Contains(part, "/") || path[2] != "" || fileExts[strings.ToLower(path[1])]) {
				continue
			}
			parts[i] = shape.replaceNames(shape.hideText(part, ".go", false))
			continue
		}
		parts[i] = proseChainRe.ReplaceAllStringFunc(part, func(chain string) string {
			names := strings.Split(chain, ".")
			replaced := make([]string, len(names))
			for j, name := range names {
				known, ok := shape.placeholders[name]
				if !ok || len(names) == 1 && !compoundNameRe.MatchString(name) {
					return chain
				}
				replaced[j] = known
			}
			return strings.Join(replaced, ".")
		})
	}
	return strings.Join(parts, "`")
}
