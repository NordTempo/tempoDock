package compose

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// hiddenMark is around the name and the value of a hidden variable (see
// hideSecrets): a byte neither a Compose file nor a variable can hold.
const hiddenMark = "\x00"

var (
	// givenRe matches what comes before a value and names it: --token=,
	// --token and a space, TOKEN=, or a header's Token: and a space.
	givenRe = regexp.MustCompile(`(?:^|[\s"'=?&;])(?:--?([A-Za-z][\w.-]*)(?:[=:]|\s+)|([A-Za-z_][\w-]*)(?:=|:\s+))`)
	// flagWordRe matches a word that is a flag, its value the next word.
	flagWordRe = regexp.MustCompile(`^--?([A-Za-z][\w.-]*)$`)
	// valueRe matches the value after givenRe: a quoted text or a word.
	valueRe = regexp.MustCompile(`^(?:(?i:bearer|basic)\s+)?(?:"[^"]*"|'[^']*'|[^\s;&]+)`)
	// urlPasswordRe matches the password of a URL anywhere in a text, up to
	// the last @ before its path.
	urlPasswordRe = regexp.MustCompile(`://[^/\s:]*:([^\s/?#]+)@`)
	// notInPasswordRe is what ends a URL's password, unless a variable
	// holds it.
	notInPasswordRe = regexp.MustCompile(`[\s/?#]`)
	hiddenRe        = regexp.MustCompile(hiddenMark + `(\w+)` + hiddenMark + `[^` + hiddenMark + `]*` + hiddenMark)
)

func mark(name, value string) (string, bool) {
	return hiddenMark + name + hiddenMark + strings.ReplaceAll(value, hiddenMark, "") + hiddenMark, true
}

// namesSecret reports whether a flag, header or variable called name is
// given a secret: its last word says so, as in api-key but not auth-user.
func namesSecret(name string) bool {
	words := strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("-._", r) })
	return len(words) > 0 && isSecretKey(words[len(words)-1]) && isSecretKey(strings.Join(words, "_"))
}

// findSecrets notes in c.given the variables the file gives to something
// secret, whatever their own names say: a flag or a variable that names a
// secret, or the password in a URL.
func (c *converter) findSecrets(services map[string]*service) {
	for _, d := range services {
		if d == nil {
			continue
		}
		c.findGiven(append(c.markedWords(d.Entrypoint), c.markedWords(d.Command)...))
		if d.Healthcheck != nil {
			c.findGiven(c.markedWords(d.Healthcheck.Test))
		}
		if d.Build != nil {
			c.findGiven([]string{c.marked(d.Build.Context.text)})
		}
		for _, e := range d.Environment {
			c.findGiven([]string{"--" + e.key, c.marked(e.value.text)})
		}
	}
}

// marked is a text with every variable in it marked.
func (c *converter) marked(text string) string {
	out, _ := interpolateHiding(text, c.lookup, mark)
	return out
}

func (c *converter) markedWords(cmd command) []string {
	words := cmd.texts()
	for i, w := range words {
		words[i] = c.marked(w)
	}
	if cmd.set && !cmd.isList {
		c.findGiven(words) // what composeWords stops before, too
		words = composeWords(words[0])
	}
	return words
}

func (c *converter) findGiven(words []string) {
	given := false // to a flag that is the word before
	for _, w := range words {
		type use struct {
			name     string
			from, to int
		}
		var uses []use
		var plain, inURL strings.Builder // inURL: values can't end a password
		for i, part := range strings.Split(w, hiddenMark) {
			switch from := plain.Len(); i % 3 {
			case 1:
				uses = append(uses, use{name: part})
			case 2:
				plain.WriteString(part)
				inURL.WriteString(notInPasswordRe.ReplaceAllString(part, "_"))
				uses[len(uses)-1].from, uses[len(uses)-1].to = from, plain.Len()
			default:
				plain.WriteString(part)
				inURL.WriteString(part)
			}
		}
		text := plain.String()
		// Of several variables, as in user/password, the ones named like
		// secrets are the secrets. When none is, all are.
		note := func(from, to int) {
			var in []string
			for _, u := range uses {
				if u.from < to && from < u.to {
					in = append(in, u.name)
				}
			}
			if slices.ContainsFunc(in, isSecretKey) {
				return
			}
			for _, name := range in {
				c.given[name] = true
			}
		}
		if given && !strings.HasPrefix(text, "-") {
			note(0, len(text))
		}
		for _, m := range urlPasswordRe.FindAllStringSubmatchIndex(inURL.String(), -1) {
			note(m[2], m[3])
		}
		for at := 0; ; {
			m := givenRe.FindStringSubmatchIndex(text[at:])
			if m == nil {
				break
			}
			nameFrom, nameTo := max(m[2], m[4]), max(m[3], m[5])
			if v := valueRe.FindStringIndex(text[at+m[1]:]); v != nil && namesSecret(text[at+nameFrom:at+nameTo]) {
				note(at+m[1], at+m[1]+v[1])
			}
			at += nameTo
		}
		m := flagWordRe.FindStringSubmatch(text)
		given = m != nil && namesSecret(m[1])
	}
}

// isSecret reports whether a variable's value stays out of the file: the
// name or the value says so, or what the file gives it to (findSecrets).
func (c *converter) isSecret(name, value string) bool {
	return value != "" && (c.given[name] || isSecretKey(name) || isSecretValue(value))
}

// hideSecrets interpolates words and marks the secret variables in them.
// The marks still hold the values, so render every word with showHidden or
// secretLine. missing is what interpolate reports.
func (c *converter) hideSecrets(words []string) (out, missing []string) {
	hide := func(name, value string) (string, bool) {
		if !c.isSecret(name, value) {
			return "", false
		}
		return mark(name, value)
	}
	out = make([]string, len(words))
	for i, w := range words {
		var miss []string
		out[i], miss = interpolateHiding(w, c.lookup, hide)
		missing = append(missing, miss...)
	}
	return out, missing
}

// secretParts are the values of the secret variables in a text, by a
// placeholder each, and masked is the text with the placeholders in their
// place: it splits as a URL whatever characters the values have.
func (c *converter) secretParts(text string) (masked string, parts map[string]secretPart) {
	out, _ := c.hideSecrets([]string{text})
	parts = map[string]secretPart{}
	var b strings.Builder
	name := ""
	for i, part := range strings.Split(out[0], hiddenMark) {
		switch i % 3 {
		case 0:
			b.WriteString(part)
		case 1:
			name = part
		case 2:
			mark := fmt.Sprintf("%s%d%s", hiddenMark, i, hiddenMark)
			parts[mark] = secretPart{name: name, value: part}
			b.WriteString(mark)
		}
	}
	return b.String(), parts
}

type secretPart struct{ name, value string }

// unmask puts parts back into a text made of a masked one: value has their
// values, message their names.
func unmask(text string, parts map[string]secretPart) (value, message string) {
	value, message = text, text
	for mark, p := range parts {
		value = strings.ReplaceAll(value, mark, p.value)
		message = strings.ReplaceAll(message, mark, "${"+p.name+"}")
	}
	return value, message
}

// holdHidden reports whether hideSecrets hid anything in words.
func holdHidden(words []string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, hiddenMark) })
}

// showHidden writes a whole text's hidden variables as ${NAME}, for a
// message.
func showHidden(s string) string { return hiddenRe.ReplaceAllString(s, "$${$1}") }

// secretLine joins words into a command line sh splits back into them,
// with each hidden value read from a secret variable of the service, and
// says so. A value that was split over several words is a variable each.
func (c *converter) secretLine(s *svc, key string, words []string) string {
	const plain, name, value = 0, 1, 2
	state, hidden := plain, ""
	lines := make([]string, len(words))
	for i, w := range words {
		for j, part := range strings.Split(w, hiddenMark) {
			if j > 0 {
				state = (state + 1) % 3
			}
			switch {
			case state == name:
				hidden = part
			case part == "":
			case state == value:
				lines[i] += `"${` + c.secretVariable(s, key, hidden, part) + `}"`
			default:
				lines[i] += shellQuote(part)
			}
		}
		if lines[i] == "" {
			lines[i] = shellQuote("")
		}
	}
	return strings.Join(lines, " ")
}

// secretVariable is the service's secret variable that holds value: name,
// or name with a number when the service has another value for it.
func (c *converter) secretVariable(s *svc, key, name, value string) string {
	if msg := validKey(name); msg != "" {
		c.warn(s, key, "%s uses the secret ${%s}, which isn't written into the start command. %s %s", key, name, name, msg)
		return name
	}
	free := name
	for n := 2; s.vars[free] != nil && s.vars[free].value != value; n++ {
		free = fmt.Sprintf("%s_%d", name, n)
	}
	if s.vars[free] == nil {
		s.vars[free] = &variable{value: value, raw: "${" + name + "}"}
	}
	s.vars[free].secret = true
	c.warn(s, key, "%s uses the secret ${%s}, so its value isn't written into the start command: the command runs in a shell and reads it from the service's secret variable %s. If the image has no shell, or its entrypoint doesn't run its arguments as a command, set the variable the image itself reads for it and take it out of the start command.", key, name, free)
	return free
}
