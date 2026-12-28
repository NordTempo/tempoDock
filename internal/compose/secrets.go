package compose

import (
	"fmt"
	"regexp"
	"strings"
)

// hiddenMark is around the name and the value of a hidden variable (see
// hideSecrets): a byte neither a Compose file nor a variable can hold.
const hiddenMark = "\x00"

var (
	// flagRe matches a flag up to its value: --token=, --token and a space.
	flagRe = regexp.MustCompile(`(?:^|[\s"'=])--?([A-Za-z][\w.-]*)(?:=|\s+)`)
	// flagWordRe matches a word that is a flag, its value the next word.
	flagWordRe = regexp.MustCompile(`^--?([A-Za-z][\w.-]*)$`)
	// valueRe matches a flag's value: a quoted text or a word.
	valueRe = regexp.MustCompile(`^(?:"[^"]*"|'[^']*'|\S+)`)
	// urlPasswordRe matches the password of a URL anywhere in a text, up to
	// the last @: one that isn't escaped can hold any character.
	urlPasswordRe = regexp.MustCompile(`://[^/\s:]*:(\S+)@`)
	hiddenRe      = regexp.MustCompile(hiddenMark + `(\w+)` + hiddenMark + `[^` + hiddenMark + `]*` + hiddenMark)
	// wholeVariableRe matches a value that is one variable and nothing else.
	wholeVariableRe = regexp.MustCompile(`^\$(?:\w+|\{[^${}]*\})$`)
	spaceRe         = regexp.MustCompile(`\s`)
)

func mark(name, value string) (string, bool) {
	return hiddenMark + name + hiddenMark + strings.ReplaceAll(value, hiddenMark, "") + hiddenMark, true
}

func secretFlag(name string) bool {
	return isSecretKey(strings.NewReplacer("-", "_", ".", "_").Replace(name))
}

// findSecrets notes in c.given the variables the file gives to something
// secret, whatever their own names say: a flag or a variable that names a
// secret, or the password in a URL.
func (c *converter) findSecrets(services map[string]*service) {
	for _, d := range services {
		if d == nil {
			continue
		}
		c.findGiven(append(d.Entrypoint.texts(), d.Command.texts()...))
		if d.Healthcheck != nil {
			c.findGiven(d.Healthcheck.Test.texts())
		}
		if d.Build != nil {
			c.findGiven([]string{d.Build.Context.text})
		}
		for _, e := range d.Environment {
			if isSecretKey(e.key) && wholeVariableRe.MatchString(e.value.text) {
				c.findGiven([]string{"--" + e.key, e.value.text})
			} else {
				c.findGiven([]string{e.value.text})
			}
		}
	}
}

func (c *converter) findGiven(words []string) {
	given := false // to a flag that is the word before
	for _, w := range words {
		type use struct {
			name     string
			from, to int
		}
		var uses []use
		var plain, solid strings.Builder // solid has no spaces in values
		marked, _ := interpolateHiding(w, c.lookup, mark)
		for i, part := range strings.Split(marked, hiddenMark) {
			switch i % 3 {
			case 1:
				uses = append(uses, use{name: part})
			case 2:
				u := &uses[len(uses)-1]
				u.from = plain.Len()
				plain.WriteString(part)
				solid.WriteString(spaceRe.ReplaceAllString(part, "_"))
				u.to = plain.Len()
			default:
				plain.WriteString(part)
				solid.WriteString(part)
			}
		}
		note := func(from, to int) {
			for _, u := range uses {
				if u.from < to && from < u.to {
					c.given[u.name] = true
				}
			}
		}
		if given {
			note(0, plain.Len())
		}
		for _, text := range []string{plain.String(), solid.String()} {
			for _, m := range urlPasswordRe.FindAllStringSubmatchIndex(text, -1) {
				note(m[2], m[3])
			}
			for at := 0; ; {
				m := flagRe.FindStringSubmatchIndex(text[at:])
				if m == nil {
					break
				}
				if v := valueRe.FindStringIndex(text[at+m[1]:]); v != nil && secretFlag(text[at+m[2]:at+m[3]]) {
					note(at+m[1], at+m[1]+v[1])
				}
				at += m[3]
			}
		}
		m := flagWordRe.FindStringSubmatch(plain.String())
		given = m != nil && secretFlag(m[1])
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
func (c *converter) hideSecrets(words []string) (out []string, secret bool, missing []string) {
	hide := func(name, value string) (string, bool) {
		if !c.isSecret(name, value) {
			return "", false
		}
		secret = true
		return mark(name, value)
	}
	out = make([]string, len(words))
	for i, w := range words {
		var miss []string
		out[i], miss = interpolateHiding(w, c.lookup, hide)
		missing = append(missing, miss...)
	}
	return out, secret, missing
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
