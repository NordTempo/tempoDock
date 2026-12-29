package compose

import (
	"bytes"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// TestGolden converts each testdata/*.yml and compares the project file,
// warnings, secret names and builds with its .golden file. The files a
// Compose file reads (.env, env_file entries) live in testdata/<name>/,
// keyed by their path relative to it. Run with -update to rewrite.
func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".yml")
		t.Run(name, func(t *testing.T) {
			in := Input{Compose: mustRead(t, path), EnvFiles: readDir(t, filepath.Join("testdata", name))}
			res, err := Convert(in)
			if err != nil {
				t.Fatal(err)
			}
			got := render(t, res)
			golden := filepath.Join("testdata", name+".golden")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if want := mustRead(t, golden); !bytes.Equal(got, want) {
				t.Errorf("%s differs from the golden file (run with -update to accept):\n%s", name, got)
			}
			assertParses(t, res.File)
			assertNoSecretValues(t, res)
		})
	}
}

// render writes a result as the golden files hold it. Secret values are
// never written: only whether one is set.
func render(t *testing.T, res Result) []byte {
	t.Helper()
	file, err := res.File.TOML()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.Write(file)
	b.WriteString("\n# warnings\n")
	for _, w := range res.Warnings {
		fmt.Fprintf(&b, "%s | %s | %s\n", w.Service, w.Key, w.Message)
	}
	b.WriteString("\n# secrets\n")
	for _, s := range res.Secrets {
		state := "(value set)"
		if s.Value == "" {
			state = "(needs a value)"
		}
		fmt.Fprintf(&b, "%s %s %s\n", s.Service, s.Key, state)
	}
	b.WriteString("\n# builds\n")
	for _, bl := range res.Builds {
		fmt.Fprintf(&b, "%s: context %s, dockerfile %s\n", bl.Service, bl.Context, bl.Dockerfile)
	}
	return b.Bytes()
}

// assertParses decodes the rendered project file strictly, as `dock apply`
// does, and checks it round-trips.
func assertParses(t *testing.T, ex apitypes.ProjectExport) {
	t.Helper()
	file, err := ex.TOML()
	if err != nil {
		t.Fatal(err)
	}
	var back apitypes.ProjectExport
	dec := toml.NewDecoder(bytes.NewReader(file))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&back); err != nil {
		t.Fatalf("the project file doesn't parse back: %v", err)
	}
	again, err := back.TOML()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(file, again) {
		t.Errorf("the project file changes on a round trip:\n%s\n---\n%s", file, again)
	}
}

// assertNoSecretValues checks that no secret's value appears anywhere in
// the project file or in a warning.
func assertNoSecretValues(t *testing.T, res Result) {
	t.Helper()
	file, err := res.File.TOML()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Secrets {
		if s.Value == "" {
			continue
		}
		if bytes.Contains(file, []byte(s.Value)) {
			t.Errorf("the value of secret %s.%s is in the project file", s.Service, s.Key)
		}
		for _, w := range res.Warnings {
			if strings.Contains(w.Message, s.Value) {
				t.Errorf("the value of secret %s.%s is in a warning: %s", s.Service, s.Key, w.Message)
			}
		}
	}
}

// TestSecretsStayOutOfTheFile checks every way a secret reaches a Compose
// file: secret-looking keys, URLs with passwords, env files and .env.
func TestSecretsStayOutOfTheFile(t *testing.T) {
	res, err := Convert(Input{
		Compose: []byte(`
services:
  api:
    image: acme/api
    env_file: api.env
    environment:
      GITHUB_TOKEN: ghp_tokenvalue1
      AMQP: amqp://user:amqppass2@queue:5672/
      SIGNING_KEY: ${SIGNING_KEY}
      LISTEN: ":8080"
`),
		EnvFiles: map[string]string{
			".env":    "SIGNING_KEY=signingvalue3\n",
			"api.env": "DB_PASSWORD=filepass4\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecretValues(t, res)
	var keys []string
	for _, s := range res.Secrets {
		if s.Value == "" {
			t.Errorf("secret %s has no value", s.Key)
		}
		keys = append(keys, s.Key)
	}
	if want := []string{"AMQP", "DB_PASSWORD", "GITHUB_TOKEN", "SIGNING_KEY"}; !slices.Equal(keys, want) {
		t.Errorf("secrets %v, want %v", keys, want)
	}
	api := res.File.Environments[0].Services[0]
	if !slices.Equal(api.Variables, keys) || api.Values["LISTEN"] != ":8080" || len(api.Values) != 1 {
		t.Errorf("variables %v, values %v", api.Variables, api.Values)
	}
}

// TestConvertErrors checks the files Convert refuses.
func TestConvertErrors(t *testing.T) {
	for name, src := range map[string]string{
		"empty":       "",
		"no services": "name: x\nservices: {}\n",
		"not yaml":    "services: [\n",
		"a list":      "- a\n- b\n",
		"bad ports":   "services:\n  web:\n    image: x\n    ports: 80\n",
	} {
		if _, err := Convert(Input{Compose: []byte(src)}); err == nil {
			t.Errorf("%s: converted, want an error", name)
		}
	}
}

func TestAServicesOwnKeysReplaceMergedOnes(t *testing.T) {
	res, err := Convert(Input{Project: "shop", Compose: []byte(`
x-app: &app
  image: anchor/app
  command: ["server", "--port", "1"]
  environment: {A: anchor, KEEP: anchor}
  depends_on: [cache]
x-env: &env {A: anchor, B: anchor}
services:
  cache: {image: example/cache}
  inherits:
    <<: *app
  list:
    <<: *app
    command: ["worker"]
    environment: {A: own}
    depends_on: []
  text:
    <<: *app
    command: sleep 5
  none:
    <<: *app
    command: null
  after:
    image: own/app
    command: ["worker"]
    environment: {A: own, <<: *env}
    <<: *app
`)})
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		image, command string
		values         map[string]string
		dependsOn      []string
	}
	anchor := map[string]string{"A": "anchor", "KEEP": "anchor"}
	cache := []string{"cache"}
	want := map[string]got{
		"cache":    {image: "example/cache"},
		"inherits": {"anchor/app", `["server","--port","1"]`, anchor, cache},
		"list":     {"anchor/app", `["worker"]`, map[string]string{"A": "own"}, nil},
		"text":     {"anchor/app", `["sleep","5"]`, anchor, cache},
		"none":     {"anchor/app", "", anchor, cache},
		"after":    {"own/app", `["worker"]`, map[string]string{"A": "own", "B": "anchor"}, cache},
	}
	for _, s := range res.File.Environments[0].Services {
		w := want[s.Name]
		if s.Image != w.image || s.StartCommand != w.command || !maps.Equal(s.Values, w.values) || !slices.Equal(s.DependsOn, w.dependsOn) {
			t.Errorf("%s: image %q, command %s, values %v, depends on %v; want %+v", s.Name, s.Image, s.StartCommand, s.Values, s.DependsOn, w)
		}
	}
}

// TestNames checks Compose names becoming Dock names.
func TestNames(t *testing.T) {
	got := assignNames([]string{"My_App", "my-app", "shared", "x.y", "__", strings.Repeat("a", 40)}, "service", reservedNames)
	want := map[string]string{
		"My_App": "my-app-2", "my-app": "my-app", "shared": "shared-2", "x.y": "x-y", "__": "service",
		strings.Repeat("a", 40): strings.Repeat("a", 32),
	}
	for in, w := range want {
		if got[in] != w {
			t.Errorf("%q: got %q, want %q", in, got[in], w)
		}
	}
}

// mustRead reads a file or fails the test.
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// readDir reads the files under dir, keyed by their path relative to it.
func readDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(mustRead(t, p))
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// TestCommandSecretsStayOutOfTheFile checks that a .env secret used by a
// command, entrypoint, health check or build context is in neither the
// project file, a warning nor a build, and that the command still reads
// it: from a secret variable, through a shell.
// A URL that becomes a reference to a template holds no secret any more,
// and a login's name isn't one because its variable is called AUTH.
func TestReferencesAreNoSecrets(t *testing.T) {
	res, err := Convert(Input{
		Compose: []byte(`services:
  db:
    image: postgres:16
    environment: {POSTGRES_USER: '${DB_USER}', POSTGRES_PASSWORD: '${DB_PASSWORD}', POSTGRES_DB: app}
  web:
    image: acme/web
    environment:
      DATABASE_URL: postgres://${DB_USER}:${DB_PASSWORD}@db:5432/app?sslmode=disable
      AUTH_DB__USER: ${DB_USER}
      GREETING: hello ${DB_USER}
`),
		EnvFiles: map[string]string{".env": "DB_USER=shop\nDB_PASSWORD=hunter2hunter2\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, s := range res.File.Environments[0].Services {
		maps.Copy(values, s.Values)
	}
	want := map[string]string{"POSTGRES_USER": "shop", "DATABASE_URL": "${{db.DATABASE_URL}}?sslmode=disable", "GREETING": "hello shop"}
	for k, v := range want {
		if values[k] != v {
			t.Errorf("%s = %q, want %q in the file (secrets: %+v)", k, values[k], v, res.Secrets)
		}
	}
}

func TestCommandSecretsStayOutOfTheFile(t *testing.T) {
	const secret = "hunter2hunter2"
	for name, tc := range map[string]struct {
		service, want string
		variables     []string
		warning       string
	}{
		"command list": {
			service:   "command: [valkey-server, --requirepass, '${CACHE_PASSWORD}']",
			want:      `valkey-server --requirepass "${CACHE_PASSWORD}"`,
			variables: []string{"CACHE_PASSWORD"},
		},
		"command text": {
			service:   "command: tunnel run --token ${TUNNEL_TOKEN}",
			want:      `tunnel run --token "${TUNNEL_TOKEN}"`,
			variables: []string{"TUNNEL_TOKEN"},
		},
		"a flag that names a secret": {
			service:   "command: tunnel run --token=${CF}",
			want:      `tunnel run --token="${CF}"`,
			variables: []string{"CF"},
		},
		"a password inside a URL": {
			service:   "command: ['--dsn', 'amqp://u:${QPW}@queue/']",
			want:      `--dsn amqp://u:"${QPW}"@queue/`,
			variables: []string{"QPW"},
		},
		"a default": {
			service:   "command: [serve, '${UNSET_PASSWORD:-" + secret + "}']",
			want:      `serve "${UNSET_PASSWORD}"`,
			variables: []string{"UNSET_PASSWORD"},
		},
		"entrypoint": {
			service:   "entrypoint: [run, --key, '${API_KEY}']\n    command: go",
			want:      `run --key "${API_KEY}" go`,
			variables: []string{"API_KEY"},
		},
		"health check": {
			service: "healthcheck: {test: [CMD, valkey-cli, -a, '${CACHE_PASSWORD}', ping]}",
		},
		"health check path": {
			service: "healthcheck: {test: 'curl http://localhost/up?token=${TUNNEL_TOKEN}'}",
		},
		"build context": {
			service: "build: 'https://u:${TUNNEL_TOKEN}@example.com/app.git'",
		},
		"build context over ssh": {
			service: "build: 'git@example.com:${TUNNEL_TOKEN}/app.git'",
			warning: "git@example.com:${TUNNEL_TOKEN}/app.git is a git repository",
		},
		"build context in one variable": {
			service: "build: '${REPO}'",
			warning: "${REPO} is a git repository",
		},
		"defaults inside defaults": {
			service: "command: [serve, '" + strings.Repeat("${UNSET:-", 40) + "x" + strings.Repeat("}", 40) + "']",
			want:    `["serve","x"]`,
		},
		"a password with an @ in a URL": {
			service:   "command: [curl, 'https://u:${ODD}@example.com']",
			want:      `curl https://u:"${ODD}"@example.com`,
			variables: []string{"ODD"},
		},
		"another value under the service's name": {
			service:   "command: [client, --token, '${TUNNEL_TOKEN}']\n    environment: {TUNNEL_TOKEN: its-own}",
			want:      `client --token "${TUNNEL_TOKEN_2}"`,
			variables: []string{"TUNNEL_TOKEN", "TUNNEL_TOKEN_2"},
		},
		"two defaults of one variable": {
			service:   "command: [serve, '${UNSET_PASSWORD:-" + secret + "1}', '${UNSET_PASSWORD:-" + secret + "2}']",
			want:      `serve "${UNSET_PASSWORD}" "${UNSET_PASSWORD_2}"`,
			variables: []string{"UNSET_PASSWORD", "UNSET_PASSWORD_2"},
		},
		"several arguments in one variable": {
			service:   "command: client ${AUTH_ARGS} now",
			want:      `client "${AUTH_ARGS}" "${AUTH_ARGS_2}" now`,
			variables: []string{"AUTH_ARGS", "AUTH_ARGS_2"},
		},
		"single quotes after an entrypoint": {
			service:   "entrypoint: printf\n    command: \"'<%s>' '${API_KEY}'\"",
			want:      `printf '<%s>' "${API_KEY}"`,
			variables: []string{"API_KEY"},
		},
		"an @ in the user of a URL": {
			service:   "command: [mail, 'smtp://me@example.com:${CF}@mail']",
			want:      `mail smtp://me@example.com:"${CF}"@mail`,
			variables: []string{"CF"},
		},
		"a URL's user and password in one variable": {
			service:   "command: [curl, 'https://${LOGIN}@example.com']",
			want:      `curl https://"${LOGIN}"@example.com`,
			variables: []string{"LOGIN"},
		},
		"a password with a space in a URL": {
			service:   "command: [curl, 'https://u:${SPACED}@example.com']",
			want:      `curl https://u:"${SPACED}"@example.com`,
			variables: []string{"SPACED"},
		},
		"part of a flag's value": {
			service:   "command: [serve, '--auth.token=pre-${LISTEN}${CF}']",
			want:      `serve --auth.token=pre-"${LISTEN}""${CF}"`,
			variables: []string{"CF", "LISTEN"},
		},
		"a flag in a variable's default": {
			service:   "command: 'serve ${UNSET:---token=" + secret + "}'",
			want:      `serve "${UNSET}"`,
			variables: []string{"UNSET"},
		},
		"a flag at the end of the entrypoint": {
			service:   "entrypoint: [serve, --token]\n    command: ['${CF}']",
			want:      `serve --token "${CF}"`,
			variables: []string{"CF"},
		},
		"a flag names it, the health check uses it": {
			service:   "command: [serve, --token, '${CF}']\n    healthcheck: {test: [CMD, serve, ping, '${CF}']}",
			want:      `serve --token "${CF}"`,
			variables: []string{"CF"},
			warning:   "serve ping '${CF}'",
		},
		"a variable names it, the command uses it": {
			service:   "command: [serve, '${CF}']\n    environment: {API_TOKEN: '${CF}'}",
			want:      `serve "${CF}"`,
			variables: []string{"API_TOKEN", "CF"},
		},
		"a secret in a variable with another name": {
			service:   "environment: {ARGS: '--requirepass ${API_KEY}'}",
			variables: []string{"ARGS"},
		},
		"escaped quotes": {
			service:   `entrypoint: 'sh -c "echo \"${API_KEY}\" z"'`,
			want:      `sh -c 'echo "'"${API_KEY}"'" z'`,
			variables: []string{"API_KEY"},
		},
		"a second command": {
			service: "command: echo a && echo b",
			want:    `["echo","a"]`,
		},
		"a number that is in a password": {
			service: "command: [serve, --workers, '${FOUR}', 'redis://u:pass4word@cache']",
			want:    `["serve","--workers","4","redis://u:pass4word@cache"]`,
		},
		"a flag at the end of the entrypoint's text": {
			service:   "entrypoint: serve --token\n    command: ['${CF}']",
			want:      `serve --token "${CF}"`,
			variables: []string{"CF"},
		},
		"a quoted flag": {
			service:   `command: 'serve "--token" "${CF}"'`,
			want:      `serve --token "${CF}"`,
			variables: []string{"CF"},
		},
		"set for one command": {
			service:   "command: [sh, -c, 'API_TOKEN=${CF} exec serve']",
			want:      `sh -c API_TOKEN="${CF}"' exec serve'`,
			variables: []string{"CF"},
		},
		"a header": {
			service:   "command: [curl, -H, 'Authorization: Bearer ${CF}', example.com]",
			want:      `curl -H 'Authorization: Bearer '"${CF}" example.com`,
			variables: []string{"CF"},
		},
		"a secret after the command": {
			service: "command: serve && echo ${API_KEY}",
			want:    `["serve"]`,
		},
		"a flag about a login": {
			service: "command: [serve, --no-auth, '--port=${LISTEN}', --auth-user, '${FOUR}']",
			want:    `["serve","--no-auth","--port=8080","--auth-user","4"]`,
		},
		"an @ in a URL's query": {
			service: "command: [curl, 'http://localhost:${LISTEN}/?mail=a@example.com']",
			want:    `["curl","http://localhost:8080/?mail=a@example.com"]`,
		},
		"after && with an entrypoint": {
			service:   "entrypoint: /entry\n    command: migrate && serve --token ${CF}",
			want:      "/entry migrate",
			variables: nil,
		},
		"several lines": {
			service:   "command: |\n      serve\n      --token ${CF}\n      --port ${LISTEN}",
			want:      `serve --token "${CF}" --port 8080`,
			variables: []string{"CF"},
		},

		"a connection string in one variable": {
			service:   "environment: {DSN: '${CONN}'}",
			variables: []string{"DSN"},
		},
		"an env file's connection string": {
			service:   "env_file: app.env",
			variables: []string{"DSN", "DSN_2", "LOGIN_PASS"},
		},

		"no secret": {
			service: "command: [serve, --port, '${LISTEN}']",
			want:    `["serve","--port","8080"]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Convert(Input{
				Compose: []byte("services:\n  app:\n    image: acme/app\n    " + tc.service + "\n"),
				EnvFiles: map[string]string{".env": "CACHE_PASSWORD=" + secret + "\nTUNNEL_TOKEN=" + secret +
					"\nCF=" + secret + "\nQPW=" + secret + "\nAPI_KEY=" + secret + "\nLISTEN=8080\nODD=" + secret + "@x\nFOUR=4\nLOGIN=u:" + secret + "\nSPACED='a " + secret + "'\nREPO=https://u:" + secret + "@example.com/app.git\nAUTH_ARGS=--password=" + secret + " 'a;b " + secret + "'\nCONN=Server=db;Password=" + secret + "\n",
					"app.env": "LOGIN_PASS=" + secret + "\nDSN=\"host=db password=${LOGIN_PASS}\"\nDSN_2=Server=db;Pwd=" + secret + "\n"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if out := string(render(t, res)); strings.Contains(out, secret) {
				t.Errorf("the secret's value is in the output:\n%s", out)
			}
			if !slices.ContainsFunc(res.Warnings, func(w Warning) bool { return strings.Contains(w.Message, tc.warning) }) && tc.warning != "" {
				t.Errorf("no warning %q in %+v", tc.warning, res.Warnings)
			}
			app := res.File.Environments[0].Services[0]
			if app.StartCommand != tc.want {
				t.Errorf("start command %s, want %s", app.StartCommand, tc.want)
			}
			if !slices.Equal(app.Variables, tc.variables) {
				t.Errorf("secret variables %v, want %v", app.Variables, tc.variables)
			}
			for _, s := range res.Secrets {
				if !strings.Contains(s.Value, secret) && s.Value != "its-own" && s.Value != "8080" {
					t.Errorf("secret %s has the value %q", s.Key, s.Value)
				}
			}
		})
	}
}

// A warning names a secret variable instead of showing its value, or any
// part or form of it. An ordinary variable's value shows.
func TestWarningsNameSecretVariables(t *testing.T) {
	const env = `API_TOKEN=Hunter2_hunter2.xyz
MIXED_TOKEN=80:Hunter2hunter2
QUOTED_TOKEN='Hunter2"hunter2'
SPLIT_TOKEN=12-34-56-78-90
CACHE=/srv/${API_TOKEN}
CF=hunter2hunter2
SHORT_TOKEN=a
COUNT=3
DATABASE_URL=postgres://app:hunter2@postgres:5432/app?sslkey=hunter2
QUEUE_URL=redis://:hunter2@cache:6379/0
REPO=https://hunter2:x-oauth-basic@git.example/a
CHECK=http://localhost/health?token=hunter2
AUTH_PORT=3001
SECRETS_DIR=./secrets
QUEUES=redis://:hunter2@cache:6379,redis://:hunter2@cache2:6379
`
	for name, tc := range map[string]struct{ service, want string }{
		"port":                {"ports: ['80:${API_TOKEN}']", `Port "80:${API_TOKEN}": "${API_TOKEN}" isn't a port number`},
		"part of a port":      {"ports: ['${MIXED_TOKEN}']", `"${MIXED_TOKEN}" isn't a port number`},
		"a port in pieces":    {"ports: ['${SPLIT_TOKEN}']", `Port "${SPLIT_TOKEN}"`},
		"protocol":            {"ports: ['80/${API_TOKEN}']", "Port 80/${API_TOKEN} is ${API_TOKEN}, and Dock routes only HTTP"},
		"long port":           {"ports: [{target: '${QUOTED_TOKEN}', published: 80}]", `"${QUOTED_TOKEN}" isn't a port number`},
		"memory":              {"mem_limit: '${API_TOKEN}'", `Memory "${API_TOKEN}" isn't a size`},
		"replicas":            {"deploy: {replicas: '${API_TOKEN}'}", "so replicas: ${API_TOKEN} isn't applied"},
		"a default":           {"deploy: {replicas: '${OTHER_TOKEN:-hunter2}'}", "so replicas: ${OTHER_TOKEN} isn't applied"},
		"bind mount":          {"volumes: ['/srv/${API_TOKEN}:/data']", "The bind mount /srv/${API_TOKEN}:/data isn't mounted"},
		"made of a secret":    {"volumes: ['${CACHE}:/data']", "The bind mount /srv/${API_TOKEN}:/data isn't mounted"},
		"volume":              {"volumes: ['${API_TOKEN}:/data']", `Volume "${API_TOKEN}" is named "api-token"`},
		"a proxy's host":      {"labels: {traefik.http.routers.a.rule: 'Host(`${QUOTED_TOKEN}`)'}", "Add ${QUOTED_TOKEN} with"},
		"beside other text":   {"labels: {caddy: '${SHORT_TOKEN}.example.com'}", "`dock domain add ${SHORT_TOKEN}.example.com -s app`"},
		"a URL's path":        {"environment: {U: 'redis://cache:6379/${API_TOKEN}'}", "${{cache.REDIS_URL}}/${API_TOKEN}"},
		"a URL":               {"environment: {U: '${DATABASE_URL}'}", "points at postgres, so it now uses the postgres template's DATABASE_URL: ${{postgres.DATABASE_URL}}?..."},
		"a URL's database":    {"environment: {U: '${QUEUE_URL}'}", "${{cache.REDIS_URL}}/0"},
		"given to a secret":   {"environment: {DB_PASSWORD: '${CF}'}\n    deploy: {mode: '${CF}'}", "so mode: ${CF} isn't applied"},
		"no secret":           {"deploy: {replicas: '${COUNT}'}", "so replicas: 3 isn't applied"},
		"a URL with a token":  {"deploy: {mode: '${REPO}'}", "so mode: https://${REPO}@git.example/a isn't applied"},
		"a health check":      {"ports: ['80:80']\n    healthcheck: {test: [CMD, curl, '${CHECK}']}", "The health check (curl '${CHECK}') isn't used"},
		"a port's number":     {"ports: ['${AUTH_PORT}:${AUTH_PORT}']\n    environment: {PORT: '${AUTH_PORT}'}", "HTTP reaches port 3001"},
		"a secret's file":     {"environment: {DB_PASSWORD_FILE: /run/secrets/db}", "points at a Compose secret file"},
		"another value":       {"environment: {API_TOKEN: other}\n    command: [serve, --token, '${API_TOKEN}']", "secret variable API_TOKEN_2"},
		"a written value":     {"env_file: app.env", "now references ${{postgres.POSTGRES_PASSWORD}}"},
		"a list of URLs":      {"environment: {U: '${QUEUES}'}", "U holds more than one URL, so it isn't rewritten"},
		"a folder":            {"volumes: ['${SECRETS_DIR}:/keys']", "The bind mount ./secrets:/keys isn't mounted"},
		"a database's name":   {"environment: {AUTH_DB_NAME: shop}", "now references ${{postgres.POSTGRES_DB}}"},
		"a number that works": {"ports: ['80:80']\n    expose: ['${COUNT}']", "3 isn't. Other services"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Convert(Input{
				Compose: []byte("name: ${CF}\nservices:\n  cache: {image: redis}\n  postgres: {image: postgres:17, environment: {POSTGRES_USER: 'u:${API_TOKEN}', POSTGRES_PASSWORD: hunter2, POSTGRES_DB: shop}}\n" +
					"  mongo: {image: mongo:8, environment: {MONGO_INITDB_ROOT_USERNAME: 'u:${API_TOKEN}'}}\n" +
					"  app:\n    image: acme/app\n    " + tc.service + "\n"),
				EnvFiles: map[string]string{".env": env, "app.env": "DB_PASSWORD=hunter2\n"},
			})
			if err != nil {
				t.Fatal(err)
			}
			app := res.File.Environments[0].Services[0]
			if app.HealthCheckPath != "" || strings.Contains(app.Values["U"], ":hunter2") {
				t.Errorf("a secret's value is in the file: %+v", app)
			}
			found := false
			for _, w := range res.Warnings {
				if text := strings.ToLower(w.Message); strings.Contains(text, "hunter2") || strings.Contains(text, "34-56") {
					t.Errorf("a secret's value is in a warning: %s", w.Message)
				}
				found = found || strings.Contains(w.Message, tc.want)
			}
			if !found {
				t.Errorf("no warning %q in %+v", tc.want, res.Warnings)
			}
		})
	}
}

// A warning that only a secret's value causes says so without the value.
func TestWarningsThatDependOnASecret(t *testing.T) {
	res, err := Convert(Input{
		Compose:  []byte("services:\n  app:\n    image: acme/app\n    ports: ['${API_TOKEN}']\n"),
		EnvFiles: map[string]string{".env": "API_TOKEN=80-90\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w.Message, "80") {
			t.Errorf("a secret's value is in a warning: %s", w.Message)
		}
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0].Message, "uses a secret variable") {
		t.Errorf("warnings %+v", res.Warnings)
	}
}

// A project named after a secret is named after its variable.
func TestAProjectsNameHoldsNoSecret(t *testing.T) {
	res, err := Convert(Input{
		Compose:  []byte("name: shop-${API_TOKEN}\nservices:\n  app: {image: acme/app}\n"),
		EnvFiles: map[string]string{".env": "API_TOKEN=hunter2\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.File.Project != "shop-api-token" {
		t.Errorf("the project is named %q", res.File.Project)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Message, `"shop-${API_TOKEN}" is named "shop-api-token"`) {
		t.Errorf("warnings %+v", res.Warnings)
	}
}

// A variable in .env that was made of a secret is one, also when the
// secret's own variable is set to something else further down.
func TestValuesMadeOfASecretStayOut(t *testing.T) {
	res, err := Convert(Input{
		Compose:  []byte("services:\n  app:\n    image: acme/app\n    environment: {FOLDER: '${FOLDER}', KIND: '${KIND}'}\n"),
		EnvFiles: map[string]string{".env": "API_TOKEN=hunter2\nBASE=x${API_TOKEN}\nFOLDER=/srv/${BASE}\nKIND=${API_TOKEN:+token}\nAPI_TOKEN=\nBASE=\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := res.File.Environments[0].Services[0]
	if len(res.Secrets) != 1 || res.Secrets[0] != (Secret{"app", "FOLDER", "/srv/xhunter2"}) || app.Values["KIND"] != "token" {
		t.Errorf("secrets %+v, values %v", res.Secrets, app.Values)
	}
}

// The warning about a secret in a command names the variable the command
// reads.
func TestCommandWarningNamesItsVariable(t *testing.T) {
	const url = "postgres://u:hunter2@db.example/app"
	res, err := Convert(Input{
		Compose:  []byte("services:\n  app:\n    image: acme/app\n    environment: {DSN: '" + url + "'}\n    command: [serve, --dsn, '${DSN}']\n"),
		EnvFiles: map[string]string{".env": "DSN=" + url + "\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Warnings, func(w Warning) bool { return strings.Contains(w.Message, "secret variable DSN.") }) {
		t.Errorf("warnings %+v", res.Warnings)
	}
}

// Nothing says whether a variable inside a JSON argument is a secret, so
// each one is named, without its value.
func TestVariablesInJSONArguments(t *testing.T) {
	for name, tc := range map[string]struct{ service, want string }{
		"one":                     {`command: [serve, --config, '{"key": "${CF}"}']`, "${CF}"},
		"in a flag":               {`command: [serve, '--config={"key": "${CF}", "port": ${LISTEN}}']`, "${CF}, ${LISTEN}"},
		"in a text":               {`command: "serve --config '{\"key\": \"${CF}\"}'"`, "${CF}"},
		"the whole argument":      {`command: [serve, --config, '${CONFIG}']`, "${CONFIG}"},
		"after an entrypoint":     {`entrypoint: [serve, '["${CF}"]']`, "${CF}"},
		"a shell test":            {`command: [sh, -c, '[ "${LISTEN}" ] && [[ "${CF}" ]] && serve']`, ""},
		"a known secret":          {`command: [serve, --config, '{"key": "${API_KEY}"}']`, ""},
		"after a shell operator":  {`entrypoint: "migrate && serve --config '{\"key\": \"${CF}\"}'"`, "${CF}"},
		"a list over lines":       {`command: [serve, "[\n  \"${CF}\"\n]"]`, "${CF}"},
		"alone in a list":         {`command: [serve, '[ "${CF}" ]']`, "${CF}"},
		"a number in a list":      {`command: [serve, '--ports=[${LISTEN}]']`, "${LISTEN}"},
		"beside a bare secret":    {`command: [serve, '[${LISTEN}, ${API_KEY}]']`, "${LISTEN}"},
		"a test that isn't one":   {`command: [serve, '[ ${LISTEN} -gt 1 ]']`, ""},
		"beside split words":      {`command: "serve ${ARGS}'{\"key\": \"${CF}\"}'"`, "${ARGS}, ${CF}"},
		"beside JSON in a script": {`command: [sh, -c, "echo '{\"a\": 1}' > /c && serve --port ${LISTEN}"]`, ""},
		"beside JSON in a string": {`command: "sh -c 'echo {\"a\":1} > /c && serve --port ${LISTEN}'"`, ""},
		"outside the JSON's word": {`command: [serve, '--port=${LISTEN}', --config, '{"a": 1}']`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Convert(Input{
				Compose:  []byte("services:\n  app:\n    image: acme/app\n    " + tc.service + "\n"),
				EnvFiles: map[string]string{".env": "CF=hunter2hunter2\nAPI_KEY=hunter2hunter2\nLISTEN=8080\nARGS=--v --c=\nCONFIG='{\"key\": \"hunter2hunter2\"}'\n"},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, w := range res.Warnings {
				if strings.Contains(w.Message, "hunter2") {
					t.Errorf("a value is in a warning: %s", w.Message)
				}
				if _, after, ok := strings.Cut(w.Message, "inside a JSON argument: "); ok {
					got, _, _ = strings.Cut(after, ". ")
				}
			}
			if got != tc.want {
				t.Errorf("warned about %q, want %q in %+v", got, tc.want, res.Warnings)
			}
		})
	}
}

// A URL to a template database becomes its reference whatever characters
// the old password has, and the old one shows up nowhere.
func TestRewrittenURLsDropTheOldPassword(t *testing.T) {
	const secret = "hu#nter?2/hunter2"
	res, err := Convert(Input{
		Compose: []byte(`services:
  postgres:
    image: postgres:17
    environment: {POSTGRES_PASSWORD: '${DB_PASSWORD}'}
  clickhouse:
    image: clickhouse/clickhouse-server:26.8
  web:
    image: acme/web
    environment:
      DATABASE_URL: postgresql://postgres:${DB_PASSWORD}@postgres:5432/app
      EVENTS_URL: clickhouse://clickhouse:9000/default?username=ch&password=${CH_PASSWORD}
      OTHER_URL: clickhouse://clickhouse:9000/default?password=literal-hunter2
      WHOLE_URL: ${WHOLE_URL}
      DEFAULT_URL: ${UNSET:-postgresql://postgres:hunter2@postgres:5432/app}
      AUTH_URL: http://auth_service:${AUTH_PORT}/v1
    command: [serve, --db, '${WHOLE_URL}']
  auth_service: {image: acme/auth}
`),
		EnvFiles: map[string]string{".env": "DB_PASSWORD=" + secret + "\nCH_PASSWORD=hunter2hunter2\nAUTH_PORT=3000\nWHOLE_URL=postgresql://postgres:hunter2@postgres:5432/app\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := string(render(t, res)); strings.Contains(out, "nter") {
		t.Errorf("part of an old password is in the output:\n%s", out)
	}
	for _, s := range res.File.Environments[0].Services {
		if s.Name != "web" {
			continue
		}
		for key, want := range map[string]string{
			"DATABASE_URL": "${{postgres.DATABASE_URL}}", "WHOLE_URL": "${{postgres.DATABASE_URL}}",
			"DEFAULT_URL": "${{postgres.DATABASE_URL}}",
		} {
			if s.Values[key] != want {
				t.Errorf("%s = %q, want %q", key, s.Values[key], want)
			}
		}
	}
	for _, s := range res.Secrets {
		if s.Key == "AUTH_URL" && s.Value != "http://auth-service:3000/v1" {
			t.Errorf("AUTH_URL = %q", s.Value)
		}
		if s.Key == "EVENTS_URL" && !strings.HasSuffix(s.Value, "password=hunter2hunter2") {
			t.Errorf("EVENTS_URL = %q", s.Value)
		}
	}
}
