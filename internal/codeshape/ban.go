package codeshape

import (
	"sort"
	"strings"
)

// Ban is what a rewrite of the code a Shape has read must not contain: the
// names it found, each with the placeholder that replaces it, and the text
// it took out of strings, comments and config values.
type Ban struct {
	names map[string]string
	texts []string
}

// genericNames are names that say nothing about the code they are in. They
// are what a rewrite reaches for, so they are not held against it.
var genericNames = wordSet(`err error ctx context args kwargs argv argc main init test tests foo bar baz tmp temp
	idx index key value val item items data result res req resp request response obj msg`)

const (
	// literalMinPhrase is the shortest string banned as a phrase.
	literalMinPhrase = 6
	// commentMinPhrase is the shortest comment banned. A comment is a
	// sentence, and a short one ("no timeout") is words anyone may use.
	commentMinPhrase = 20
)

// Ban reads the ban off what the Shape has seen so far. Names under three
// letters and generic ones are let through: they identify nothing. A string
// that is a single word is banned as a word; anything longer as a phrase.
func (shape *Shape) Ban() *Ban {
	ban := &Ban{names: map[string]string{}}
	for name, placeholder := range shape.placeholders {
		if len(name) >= 3 && !genericNames[strings.ToLower(name)] {
			ban.names[name] = placeholder
		}
	}
	seen := map[string]bool{}
	add := func(text string, minPhrase int) {
		text = strings.TrimSpace(text)
		if text == "" || seen[text] {
			return
		}
		seen[text] = true
		isWord := nameStart([]rune(text)[0])
		for _, char := range text {
			isWord = isWord && namePart(char)
		}
		switch {
		case isWord && len(text) >= 4 && !genericNames[strings.ToLower(text)] && !keywords[text]:
			if _, named := ban.names[text]; !named {
				ban.names[text] = "…"
			}
		case !isWord && len(text) >= minPhrase:
			ban.texts = append(ban.texts, text)
		}
	}
	for _, literal := range shape.literals {
		add(literal, literalMinPhrase)
	}
	for _, comment := range shape.comments {
		if len(comment) >= commentMinPhrase {
			add(comment, commentMinPhrase)
		}
	}
	// Longest first, so a phrase goes before a phrase inside it.
	sort.Slice(ban.texts, func(i, j int) bool {
		if len(ban.texts[i]) != len(ban.texts[j]) {
			return len(ban.texts[i]) > len(ban.texts[j])
		}
		return ban.texts[i] < ban.texts[j]
	})
	return ban
}

// List is the ban as a rewriter is told it: the names in order, then the
// texts, longest first.
func (ban *Ban) List() []string {
	list := make([]string, 0, len(ban.names)+len(ban.texts))
	for name := range ban.names {
		list = append(list, name)
	}
	sort.Strings(list)
	return append(list, ban.texts...)
}

// Code replaces every banned name and text in code.
func (ban *Ban) Code(code string) string { return ban.replace(code, false) }

// Prose replaces them in a sentence. One kind of word is left: a banned name
// that is all lower-case letters, such as "timeout" or "client". In a
// sentence that is an English word far more often than it is the variable,
// and replacing it would turn "there is no timeout" into "there is no v7".
// A name with a capital, a digit or an underscore is replaced wherever it
// is, and so is any name that is called or qualified ("client.send(").
func (ban *Ban) Prose(sentence string) string { return ban.replace(sentence, true) }

func (ban *Ban) replace(text string, prose bool) string {
	for _, banned := range ban.texts {
		text = strings.ReplaceAll(text, banned, "…")
	}
	chars := []rune(text)
	var out strings.Builder
	for i := 0; i < len(chars); {
		if !nameStart(chars[i]) {
			// A number takes its letters with it: 10ms is not the name "ms".
			end := i + 1
			if chars[i] >= '0' && chars[i] <= '9' {
				for end < len(chars) && namePart(chars[end]) {
					end++
				}
			}
			out.WriteString(string(chars[i:end]))
			i = end
			continue
		}
		end := i
		for end < len(chars) && namePart(chars[end]) {
			end++
		}
		word := string(chars[i:end])
		// Part of a call or a qualified name: code, even in a sentence.
		inCode := end < len(chars) && chars[end] == '(' ||
			end+1 < len(chars) && chars[end] == '.' && nameStart(chars[end+1]) ||
			i > 1 && chars[i-1] == '.' && namePart(chars[i-2])
		plainWord := prose && !inCode && strings.ToLower(word) == word && !strings.ContainsAny(word, "_0123456789")
		if placeholder, banned := ban.names[word]; banned && !plainWord {
			out.WriteString(placeholder)
		} else {
			out.WriteString(word)
		}
		i = end
	}
	return out.String()
}
