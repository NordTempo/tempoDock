package compose

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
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
	valueRe = regexp.MustCompile(`^(?:(?i:bearer|basic)\s+)?(?:"[^"]*"|'[^']*'|\S+)`)
	// urlPasswordRe matches the password of a URL anywhere in a text, up to
	// the last @ before its path.
	urlPasswordRe = regexp.MustCompile(`://[^/\s:]*:([^\s/?#]+)@`)
	// notInPasswordRe is what ends a URL's password, unless a variable
	// holds it.
	notInPasswordRe = regexp.MustCompile(`[\s/?#]`)
	// jsonRe matches where a JSON object or list starts, and no shell test.
	jsonRe   = regexp.MustCompile(`\{\s*"|\[["{]|(?:\[\s*\n|=\[)\s*["{]`)
	hiddenRe = regexp.MustCompile(hiddenMark + `(\w+)` + hiddenMark + `[^` + hiddenMark + `]*` + hiddenMark)
)

func (c *converter) mark(name, value string) (string, bool) {
	value = hidden(name, value, c.mask)
	return hiddenMark + name + hiddenMark + strings.ReplaceAll(value, hiddenMark, "") + hiddenMark, true
}

// namesSecret reports whether a flag, header or variable called name is
// given a secret: its last word says so, as in api-key but not auth-user.
func namesSecret(name string) bool {
	words := strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("-._", r) })
	return len(words) > 0 && isSecretKey(words[len(words)-1])
}

// findSecrets notes in c.given the variables the file gives to something
// secret, whatever their own names say: a flag or a variable that names a
// secret, or the password in a URL.
// It also notes the ones in .env that are made of a secret.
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
	lines, _ := parseEnvFile(c.files[".env"], nil, func(name, value string) (string, bool) {
		return hiddenMark + value, !strings.Contains(value, hiddenMark) && c.isSecret(name, value) && !c.isPlain(name, value)
	})
	for _, l := range lines {
		value := strings.ReplaceAll(l.value, hiddenMark, "")
		if value != l.value && !c.isSecret(l.key, value) {
			c.given[l.key], c.made[l.key] = true, true
		}
	}
}

// numberRe matches the number after a mask whose name has a mask for
// another value already, also as %q writes it.
var numberRe = regexp.MustCompile(`(?:\x01|\\x01)\d+(?:\x01|\\x01)`)

// holdsOne reports whether a text has a secret variable in it, not one
// that only its name makes one (isPlain).
func (c *converter) holdsOne(text string) bool {
	found := false
	interpolateHiding(text, c.lookup, func(name, value string) (string, bool) {
		found = found || c.isSecret(name, value) && !c.isPlain(name, value)
		return "", false
	})
	return found
}

// mask is what a secret variable's value reads as in the conversion that
// the warnings are from: ${NAME}, one of its own for each value. A URL with
// a password keeps the parts that aren't secret. It is a hideFunc.
func (c *converter) mask(name, value string) (string, bool) {
	if c.masks == nil || c.made[name] || c.masks[value] == value || !c.isSecret(name, value) || c.isPlain(name, value) {
		return "", false
	}
	if m, ok := c.masks[value]; ok {
		return m, true
	}
	m := "${" + name + "}"
	if n := c.masked[name]; n > 0 {
		m += "\x01" + strconv.Itoa(n) + "\x01"
	}
	c.masked[name]++
	if u, ok := splitURL(value); ok {
		if u.password != "" && !isSecretKey(name) {
			_, address, _ := strings.Cut(value, ":"+u.password+"@")
			address = urlPasswordRe.ReplaceAllString(address, "://:...@")
			m = u.scheme + "://" + m + "@" + queryRe.ReplaceAllString(address, "?...")
		} else {
			m = u.scheme + "://" + u.host + "/" + m
		}
	}
	c.masks[value], c.masks[m] = m, m
	return m, true
}

// plainRe matches the names of variables that hold no secret, whatever
// else they say: AUTH_DB_USER, SECRETS_DIR.
var plainRe = regexp.MustCompile(`(?i)_(?:USER|USERNAME|NAME|DB|DIR)$`)

// isPlain reports whether a value is no secret, though its variable's name
// says so: the path of a Compose secret, a port, or what plainRe matches.
func (c *converter) isPlain(name, value string) bool {
	switch {
	case strings.HasPrefix(value, "/run/secrets/"):
		return true
	case c.given[name] || isSecretValue(value):
		return false
	case strings.HasSuffix(strings.ToUpper(name), "PORT"):
		_, err := parsePortNumber(value)
		return err == nil
	}
	return plainRe.MatchString(name)
}

// literal is a value the file gives name as written: masked like the same
// value from a variable, so the two still match.
func (c *converter) literal(name, value string) string {
	if _, isURL := splitURL(value); isURL {
		return value
	}
	return hidden(name, value, c.mask)
}

// maskedWarnings gives each warning the text it has with every secret
// masked. One that depends on a secret's value has none, and says only what
// it is about.
func maskedWarnings(warnings, masked []warning) []warning {
	type about struct{ service, key, format string }
	of := func(w warning) about { return about{w.Service, w.Key, w.format} }
	same := map[warning]int{}
	for i := range masked {
		masked[i].Message = numberRe.ReplaceAllString(masked[i].Message, "")
		same[masked[i]]++
	}
	var changed []int
	left, texts := map[about]int{}, map[about][]string{}
	for i, w := range warnings {
		if w.format == readsSecret {
			continue
		}
		if same[w] > 0 {
			same[w]--
			continue
		}
		changed = append(changed, i)
		left[of(w)]++
	}
	for _, w := range masked {
		if same[w] > 0 {
			same[w]--
			texts[of(w)] = append(texts[of(w)], w.Message)
		}
	}
	for _, i := range changed {
		w := &warnings[i]
		if a := of(*w); len(texts[a]) == left[a] {
			w.Message, texts[a] = texts[a][0], texts[a][1:]
			left[a]--
		} else {
			w.Message = "This uses a secret variable, and Dock doesn't take it over as written. Its value isn't shown here: compare it with the Compose file after importing."
		}
	}
	return warnings
}

// marked is a text with every variable in it marked.
func (c *converter) marked(text string) string {
	out, _ := interpolateHiding(text, c.lookup, c.mark)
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
		note := func(from, to int) {
			for _, u := range uses {
				if u.from < to && from < u.to {
					c.given[u.name] = true
				}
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
	return value != "" && (c.given[name] || isSecretKey(name) || isSecretValue(value) || c.masks[value] == value)
}

// hideSecrets interpolates words and marks the secret variables in them.
// The marks still hold the values, so render every word with showHidden or
// secretLine. missing is what interpolate reports.
func (c *converter) hideSecrets(words []string) (out, missing []string) {
	hide := func(name, value string) (string, bool) {
		if !c.isSecret(name, value) {
			return "", false
		}
		return c.mark(name, value)
	}
	out = make([]string, len(words))
	for i, w := range words {
		var miss []string
		out[i], miss = interpolateHiding(w, c.lookup, hide)
		missing = append(missing, miss...)
	}
	return out, missing
}

// secretParts are the values of the secret variables in a text.
func (c *converter) secretParts(text string) []string {
	out, _ := c.hideSecrets([]string{text})
	var parts []string
	for i, part := range strings.Split(out[0], hiddenMark) {
		if i%3 == 2 {
			parts = append(parts, part)
		}
	}
	return parts
}

// holdsJSON reports whether an argument is JSON, --flag= before it or not,
// or has some in it.
func holdsJSON(arg string) bool {
	if jsonRe.MatchString(arg) {
		return true
	}
	if _, value, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(arg, "-") {
		arg = value
	}
	arg = strings.TrimSpace(arg)
	return (strings.HasPrefix(arg, "[") || strings.HasPrefix(arg, "{")) && json.Valid([]byte(arg))
}

// namesInJSON are the variables, as ${NAME}, whose values a command writes
// into an argument that holds JSON, but for the ones known to be secret.
func (c *converter) namesInJSON(cmd command) []string {
	words := cmd.texts()
	for i, w := range words {
		words[i] = c.marked(w)
	}
	if cmd.set && !cmd.isList {
		words = splitWords(words[0], "")
	}
	if isScript(words) {
		words = splitWords(words[2], "")
	}
	const name, value = 1, 2
	state, variable := 0, ""
	var names []string
	named := map[string]bool{}
	for _, w := range words {
		var plain strings.Builder
		var open []string
		for i, part := range strings.Split(w, hiddenMark) {
			if i > 0 {
				state = (state + 1) % 3
			}
			if state == name {
				variable = part
				continue
			}
			if state == value && c.isSecret(variable, part) {
				part = "0" // valid in and out of quotes
			} else if state == value && part != "" {
				open = append(open, "${"+variable+"}")
			}
			plain.WriteString(part)
		}
		if !holdsJSON(plain.String()) {
			continue
		}
		for _, n := range open {
			if !named[n] {
				names, named[n] = append(names, n), true
			}
		}
	}
	return names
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

// readsSecret is a warning that is given names only, no values.
const readsSecret = "%s uses the secret ${%s}, so its value isn't written into the start command: the command runs in a shell and reads it from the service's secret variable %s. If the image has no shell, or its entrypoint doesn't run its arguments as a command, set the variable the image itself reads for it and take it out of the start command."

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
	c.warn(s, key, readsSecret, key, name, free)
	return free
}
