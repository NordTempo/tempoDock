//go:build !dockcli

package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/backup"
	"github.com/NordTempo/tempoDock/internal/cli/output"
	"github.com/NordTempo/tempoDock/internal/config"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/storagecheck"
)

const (
	envRestoreRepository = "DOCK_RESTORE_REPOSITORY"
	envRestoreEndpoint   = "DOCK_RESTORE_S3_ENDPOINT"
	envRestoreBucket     = "DOCK_RESTORE_S3_BUCKET"
	envRestorePath       = "DOCK_RESTORE_S3_PATH"
	envRestoreAccessKey  = "DOCK_RESTORE_S3_ACCESS_KEY_ID"
	envRestoreSecretKey  = "DOCK_RESTORE_S3_SECRET_ACCESS_KEY"
	envRestoreRegion     = "DOCK_RESTORE_S3_REGION"
	envRestorePathStyle  = "DOCK_RESTORE_S3_PATH_STYLE"
	envRestorePassword   = "DOCK_RESTORE_PASSWORD"
	envRestoreSFTPPass   = "DOCK_RESTORE_SFTP_PASSWORD"
	envRestoreSFTPKey    = "DOCK_RESTORE_SFTP_KEY_FILE"
	envRestoreHostKey    = "DOCK_RESTORE_SFTP_HOST_KEY"
	envRestoreDAVUser    = "DOCK_RESTORE_WEBDAV_USER"
	envRestoreDAVPass    = "DOCK_RESTORE_WEBDAV_PASSWORD"
)

const fetchReachTimeout = 3 * time.Minute

type resticFunc func(ctx context.Context, image string, env map[string]string, volumes, args []string, stdout io.Writer) (stderr string, err error)

// rcloneFunc puts the rclone binary of image into a new volume for restic
// to mount at backup.RcloneDir, and answers it and how to remove it.
type rcloneFunc func(ctx context.Context, image string) (volume string, remove func(), err error)

// remoteCheck signs in to an SFTP server (its host key pinned) or WebDAV
// folder.
type remoteCheck func(ctx context.Context, r backup.Remote) (hostKey string, err error)

// hostKeyProbe answers the host key of type keyType (empty: any) of the
// SSH server at address, without signing in.
type hostKeyProbe func(ctx context.Context, address, keyType string) (string, error)

type asker func(label string, secret bool) (string, error)

type fetchBackupOptions struct {
	out         string
	image       string
	rcloneImage string

	getenv  func(string) (string, bool)
	ask     asker
	restic  resticFunc
	rclone  rcloneFunc
	check   remoteCheck
	hostKey hostKeyProbe
}

// newAdminFetchBackupCmd is `dock admin fetch-backup`: the newest control
// plane backup out of the backup repository in a bucket, as the archive
// `dock admin restore` takes. install.sh --restore-from-bucket runs it on a
// fresh server after the old one is lost (ADR 0098).
func newAdminFetchBackupCmd() *cobra.Command {
	o := fetchBackupOptions{
		image: config.Default().Backup.ResticImage, rcloneImage: config.Default().Backup.RcloneImage,
		getenv: os.LookupEnv, restic: dockerRestic, rclone: dockerRclone, check: checkRemote, hostKey: probeHostKey,
	}
	cmd := &cobra.Command{
		Use:   "fetch-backup",
		Short: "Fetch the newest control plane backup from backup storage (root; needs only Docker)",
		Long: `Fetch the newest control plane backup out of the backup repository in an S3
bucket, on an SFTP server or in a WebDAV folder, and write it as an archive
for install.sh --restore (dock admin restore). It is for a server that is
gone: it runs before Dock is installed, needs only Docker, and reads
nothing from this machine.

The repository comes from the environment; what is missing is asked on the
terminal (secrets without echo). A bucket:

  DOCK_RESTORE_S3_ENDPOINT           the store's URL, e.g. https://fsn1.your-objectstorage.com
  DOCK_RESTORE_S3_BUCKET             the bucket
  DOCK_RESTORE_S3_PATH               the folder in the bucket (may be empty)
  DOCK_RESTORE_S3_ACCESS_KEY_ID      the bucket's keys
  DOCK_RESTORE_S3_SECRET_ACCESS_KEY
  DOCK_RESTORE_S3_REGION             optional
  DOCK_RESTORE_S3_PATH_STYLE         optional: 0 puts the bucket in the host name
                                     (default 1: in the path, as Dock's storage connections)
  DOCK_RESTORE_PASSWORD              the backup repository's password
  DOCK_RESTORE_REPOSITORY            instead of endpoint, bucket and folder: the whole
                                     restic URL, s3:https://<endpoint>/<bucket>/<folder>

An SFTP server or WebDAV folder: the repository as dock backup status
names it, and how to sign in.

  DOCK_RESTORE_REPOSITORY            sftp://<user>@<host>[:<port>]/<folder>
                                     or webdav:https://<host>/<path>/<folder>
  DOCK_RESTORE_SFTP_PASSWORD         the SFTP password, or
  DOCK_RESTORE_SFTP_KEY_FILE         a file with the SFTP private key
  DOCK_RESTORE_SFTP_HOST_KEY         the server's host key ("ssh-ed25519 AAAA...") or
                                     fingerprint ("SHA256:..."); without it the key the
                                     server shows is asked about on the terminal
  DOCK_RESTORE_WEBDAV_USER           the WebDAV user and password
  DOCK_RESTORE_WEBDAV_PASSWORD
  DOCK_RESTORE_PASSWORD              the backup repository's password

The archive is streamed to FILE.partial, checked from start to end, then
renamed: a fetch that fails leaves no file. It holds every secret of the
platform, is created 0600 and never overwrites a file.`,
		Example: `  sudo dock admin fetch-backup -o /root/dock.tar
  curl -fsSL https://dock.nordtempo.com/install.sh | sudo bash -s -- --restore-from-bucket`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f, ok := cmd.InOrStdin().(*os.File); ok && term.IsTerminal(int(f.Fd())) {
				o.ask = terminalAsker(f, cmd.ErrOrStderr())
			}
			return fetchBackup(cmd.Context(), cmd.ErrOrStderr(), o)
		},
	}
	cmd.Flags().StringVarP(&o.out, "output", "o", "", "archive to write; default ./dock-recovered-<time>.tar")
	cmd.Flags().StringVar(&o.image, "restic-image", o.image, "image with the restic binary")
	cmd.Flags().StringVar(&o.rcloneImage, "rclone-image", o.rcloneImage, "image with the rclone binary, for SFTP and WebDAV")
	return cmd
}

func terminalAsker(in *os.File, out io.Writer) asker {
	lines := bufio.NewReader(in)
	return func(label string, secret bool) (string, error) {
		_, _ = fmt.Fprintf(out, "%s: ", label)
		if secret {
			b, err := term.ReadPassword(int(in.Fd()))
			_, _ = fmt.Fprintln(out)
			return strings.TrimSpace(string(b)), err
		}
		s, err := lines.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || s == "") {
			return "", err
		}
		return strings.TrimSpace(s), nil
	}
}

func restoreRepo(getenv func(string) (string, bool), ask asker) (backup.Repo, error) {
	var missing []string

	var value envValue = func(name, label string, secret, mayBeEmpty bool) (string, error) {
		v, set := getenv(name)
		if v = strings.TrimSpace(v); v != "" || (set && mayBeEmpty) {
			return v, nil
		}
		if ask == nil {
			if !mayBeEmpty {
				missing = append(missing, name)
			}
			return "", nil
		}
		for {
			v, err := ask(label, secret)
			if err != nil {
				return "", fmt.Errorf("read %s from the terminal: %w", name, err)
			}
			if v != "" || mayBeEmpty {
				return v, nil
			}
		}
	}

	whole, _ := getenv(envRestoreRepository)
	whole = strings.TrimSpace(whole)
	if whole == "" && ask != nil && strings.TrimSpace(firstEnv(getenv, envRestoreEndpoint, envRestoreBucket)) == "" {
		var err error
		if whole, err = askRemote(ask); err != nil {
			return backup.Repo{}, err
		}
	}
	if strings.HasPrefix(whole, "sftp:") || strings.HasPrefix(whole, "webdav:") {
		return remoteRepo(whole, getenv, ask, value, &missing)
	}

	var repo backup.Repo
	var err error
	if repo.URL = whole; repo.URL != "" {
		if _, _, _, err := backup.ParseS3URL(repo.URL); err != nil {
			return repo, usageError(envRestoreRepository+": "+err.Error(), "It is the restic URL of the backup repository: s3:https://<endpoint>/<bucket>/<folder>, or sftp://<user>@<host>/<folder> or webdav:https://<host>/<folder> as dock backup status names it.")
		}
	} else {
		var endpoint, bucket, folder string
		if endpoint, err = value(envRestoreEndpoint, "S3 endpoint (like https://fsn1.your-objectstorage.com)", false, false); err != nil {
			return repo, err
		}
		if bucket, err = value(envRestoreBucket, "Bucket", false, false); err != nil {
			return repo, err
		}
		if folder, err = value(envRestorePath, "Folder in the bucket (Enter for none)", false, true); err != nil {
			return repo, err
		}
		if folder = strings.Trim(folder, "/"); folder != "" {
			if err := backup.ValidPath(folder); err != nil {
				return repo, usageError(envRestorePath+": "+err.Error(), "It is the folder the backup repository is in, as the storage connection had it.")
			}
		}
		repo.URL = backup.S3URL(endpoint, bucket, folder)
	}
	if repo.AccessKeyID, err = value(envRestoreAccessKey, "Access key ID", false, false); err != nil {
		return repo, err
	}
	if repo.SecretAccessKey, err = value(envRestoreSecretKey, "Secret access key (not shown)", true, false); err != nil {
		return repo, err
	}
	if repo.Password, err = value(envRestorePassword, "Backup repository password (not shown)", true, false); err != nil {
		return repo, err
	}
	if len(missing) > 0 {
		return repo, usageError("missing "+strings.Join(missing, ", "),
			"Set them in the environment, or run it on a terminal to be asked. "+envRestoreRepository+" (s3:https://<endpoint>/<bucket>/<folder>) can stand in for endpoint, bucket and folder; for an SFTP server or WebDAV folder it is sftp://<user>@<host>/<folder> or webdav:https://<host>/<folder>.")
	}
	if err := backup.ValidateURL(repo.URL); err != nil {
		return repo, usageError(err.Error(), "Check "+envRestoreEndpoint+" and "+envRestoreBucket+".")
	}
	region, _ := getenv(envRestoreRegion)
	repo.Region = strings.TrimSpace(region)

	style, _ := getenv(envRestorePathStyle)
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "", "1", "true":
		repo.PathStyle = true
	case "0", "false":
	default:
		return repo, usageError(envRestorePathStyle+" must be 1 or 0", "1 addresses the bucket in the URL's path, 0 in the host name.")
	}
	return repo, nil
}

// envValue is the variable name, else what the terminal answers to label;
// with no terminal a name that may not be empty is noted as missing.
type envValue func(name, label string, secret, mayBeEmpty bool) (string, error)

func firstEnv(getenv func(string) (string, bool), names ...string) string {
	for _, n := range names {
		if v, _ := getenv(n); strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// askRemote asks where the backups are kept: empty for a bucket, else the
// SFTP or WebDAV repository's name.
func askRemote(ask asker) (string, error) {
	for {
		kind, err := ask("Backups kept in: s3, sftp or webdav (Enter for s3)", false)
		if err != nil {
			return "", fmt.Errorf("read the storage kind from the terminal: %w", err)
		}
		var label, prefix string
		switch strings.ToLower(kind) {
		case "", "s3":
			return "", nil
		case "sftp":
			label = "SFTP repository (sftp://user@host[:port]/folder)"
		case "webdav":
			label, prefix = "WebDAV repository (https://host/path/folder)", "webdav:"
		default:
			continue
		}
		for {
			v, err := ask(label, false)
			if err != nil {
				return "", fmt.Errorf("read the repository from the terminal: %w", err)
			}
			if v != "" {
				if !strings.HasPrefix(v, prefix) {
					v = prefix + v
				}
				return v, nil
			}
		}
	}
}

// remoteRepo is the SFTP or WebDAV repository named whole, with what signs
// in to it from the environment or the terminal. An SFTP server's host
// key is pinned later, by pinHostKey.
func remoteRepo(whole string, getenv func(string) (string, bool), ask asker, value envValue, missing *[]string) (backup.Repo, error) {
	remote, err := backup.ParseRemoteURL(whole)
	if err != nil {
		return backup.Repo{}, usageError(envRestoreRepository+": "+err.Error(), "It is the repository as dock backup status names it.")
	}
	if remote.Kind == apitypes.StorageSFTP {
		keyFile := strings.TrimSpace(firstEnv(getenv, envRestoreSFTPKey))
		if keyFile == "" {
			pw := firstEnv(getenv, envRestoreSFTPPass)
			if pw == "" && ask != nil {
				if pw, err = ask("SFTP password (not shown; Enter to sign in with a key file)", true); err != nil {
					return backup.Repo{}, fmt.Errorf("read %s from the terminal: %w", envRestoreSFTPPass, err)
				}
				if pw == "" {
					if keyFile, err = value(envRestoreSFTPKey, "Private key file", false, false); err != nil {
						return backup.Repo{}, err
					}
				}
			}
			if pw == "" && keyFile == "" {
				*missing = append(*missing, envRestoreSFTPPass+" or "+envRestoreSFTPKey)
			}
			remote.Password = pw
		}
		if keyFile != "" {
			key, err := os.ReadFile(keyFile)
			if err != nil {
				return backup.Repo{}, usageError(envRestoreSFTPKey+": "+err.Error(), "It is the file with the private key that signs in to the SFTP server.")
			}
			remote.PrivateKey = string(key)
		}
	} else {
		if remote.User, err = value(envRestoreDAVUser, "WebDAV user", false, false); err != nil {
			return backup.Repo{}, err
		}
		if remote.Password, err = value(envRestoreDAVPass, "WebDAV password (not shown)", true, false); err != nil {
			return backup.Repo{}, err
		}
	}
	password, err := value(envRestorePassword, "Backup repository password (not shown)", true, false)
	if err != nil {
		return backup.Repo{}, err
	}
	if len(*missing) > 0 {
		return backup.Repo{}, usageError("missing "+strings.Join(*missing, ", "), "Set them in the environment, or run it on a terminal to be asked.")
	}
	return remote.Repo(password), nil
}

// sshKeyTypes are the host key types a fingerprint can be of, by the
// name providers put before it ("ED25519 SHA256:..."); a bare one is
// tried against each in turn.
var sshKeyTypes = []struct{ name, keyType string }{
	{"ED25519", "ssh-ed25519"}, {"ECDSA", "ecdsa-sha2-nistp256"}, {"ECDSA", "ecdsa-sha2-nistp384"},
	{"ECDSA", "ecdsa-sha2-nistp521"}, {"RSA", "ssh-rsa"},
}

// pinHostKey pins the host key of remote's SFTP server before anything
// signs in to it: the one DOCK_RESTORE_SFTP_HOST_KEY names (a key, or a
// fingerprint the server's key of that type must have), else the one it
// shows if a person says yes on the terminal.
func pinHostKey(ctx context.Context, stderr io.Writer, remote *backup.Remote, getenv func(string) (string, bool), ask asker, probe hostKeyProbe) error {
	given := strings.TrimSpace(firstEnv(getenv, envRestoreHostKey))
	unreachable := func(err error) error {
		return &output.Error{Exit: output.ExitUnreachable, Err: err, Message: err.Error(),
			Hint: "Check " + envRestoreRepository + " and that this server can reach the SFTP server (DNS, firewall)."}
	}
	if given != "" {
		if k, err := storagecheck.ParseHostKey(given); err == nil {
			remote.HostKey = storagecheck.MarshalHostKey(k)
			return nil
		}
		name, _, found := strings.Cut(given, "SHA256:")
		if !found {
			return usageError(envRestoreHostKey+" is neither a host key nor a fingerprint", `It is the server's key ("ssh-ed25519 AAAA...") or its SHA256 fingerprint ("SHA256:..."), as the storage provider publishes it.`)
		}
		name = strings.TrimSpace(name)
		var shown []string
		var lastErr error
		for _, t := range sshKeyTypes {
			if name != "" && !strings.EqualFold(name, t.name) {
				continue
			}
			key, err := probe(ctx, remote.Address, t.keyType)
			if err != nil {
				lastErr = err
				continue
			}
			fp := fingerprintOf(key)
			if sha256Part(fp) == sha256Part(given) {
				remote.HostKey = key
				return nil
			}
			shown = append(shown, fp)
		}
		if len(shown) == 0 {
			if lastErr == nil {
				lastErr = fmt.Errorf("the SFTP server at %s has no %s host key", remote.Address, name)
			}
			return unreachable(lastErr)
		}
		return &output.Error{Exit: output.ExitAuth, Message: "the SFTP server at " + remote.Address + " shows host key " + strings.Join(shown, ", ") + ", not " + given + "; nothing was sent to it",
			Hint: "Check that it is the right server. If its key changed on purpose, set " + envRestoreHostKey + " to the new one."}
	}
	key, err := probe(ctx, remote.Address, "")
	if err != nil {
		return unreachable(err)
	}
	fp := fingerprintOf(key)
	if ask == nil {
		return usageError("the SFTP server at "+remote.Address+" shows host key "+fp+"; nothing says to trust it, so nothing was sent to it",
			"Check it against the key the storage provider publishes, then set "+envRestoreHostKey+"="+sha256Part(fp)+", or run it on a terminal to be asked.")
	}
	_, _ = fmt.Fprintf(stderr, "The SFTP server at %s shows host key %s.\n", remote.Address, fp)
	for {
		yes, err := ask("Is it the server's? Trust it (yes/no)", false)
		if err != nil {
			return fmt.Errorf("read the answer from the terminal: %w", err)
		}
		switch strings.ToLower(yes) {
		case "yes", "y":
			remote.HostKey = key
			return nil
		case "no", "n":
			return &output.Error{Exit: output.ExitAuth, Message: "the SFTP server's host key wasn't trusted; nothing was fetched",
				Hint: "Check the key against the one the storage provider publishes, and " + envRestoreRepository + "."}
		}
	}
}

// signInError is a remote check's err as the fetch reports it.
func signInError(t fetchTarget, err error) error {
	if _, ok := errors.AsType[*storagecheck.RefusedError](err); ok {
		return &output.Error{Exit: output.ExitAuth, Err: err, Message: err.Error(), Hint: t.keys}
	}
	if _, ok := errors.AsType[*storagecheck.HostKeyChangedError](err); ok {
		return &output.Error{Exit: output.ExitAuth, Err: err, Message: err.Error(), Hint: "Check that it is the right server, then run it again."}
	}
	return &output.Error{Exit: output.ExitUnreachable, Err: err, Message: err.Error(), Hint: t.reach}
}

// sha256Part is the "SHA256:..." of a fingerprint, without the algorithm
// before it or anything after.
func sha256Part(fp string) string {
	_, after, _ := strings.Cut(fp, "SHA256:")
	after, _, _ = strings.Cut(after, " ")
	return "SHA256:" + strings.TrimRight(after, "=")
}

func fingerprintOf(key string) string {
	k, err := storagecheck.ParseHostKey(key)
	if err != nil {
		return key
	}
	return storagecheck.Fingerprint(k)
}

// checkRemote is remoteCheck over the network.
func checkRemote(ctx context.Context, r backup.Remote) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if r.Kind == apitypes.StorageSFTP {
		return storagecheck.CheckSFTP(ctx, storagecheck.SFTP{Address: r.Address, User: r.User, Password: r.Password, PrivateKey: r.PrivateKey, HostKey: r.HostKey})
	}
	return "", storagecheck.CheckWebDAV(ctx, http.DefaultClient, storagecheck.WebDAV{URL: r.Address, User: r.User, Password: r.Password})
}

func probeHostKey(ctx context.Context, address, keyType string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return storagecheck.ServerHostKey(ctx, address, keyType)
}

type resticSnapshot struct {
	ID      string    `json:"id"`
	ShortID string    `json:"short_id"`
	Time    time.Time `json:"time"`
}

func fetchBackup(ctx context.Context, stderr io.Writer, o fetchBackupOptions) error {
	path := o.out
	if path == "" {
		path = fmt.Sprintf("dock-recovered-%s.tar", time.Now().Format("20060102-150405"))
	}
	if _, err := os.Lstat(path); err == nil {
		return usageError(path+" already exists", "Pick another name with -o.")
	}
	repo, err := restoreRepo(o.getenv, o.ask)
	if err != nil {
		return err
	}
	t := targetOf(repo)
	var volumes []string
	if repo.Remote != nil {
		_, _ = fmt.Fprintf(stderr, "Signing in to the %s at %s...\n", t.noun, repo.Remote.Address)
		if repo.Remote.Kind == apitypes.StorageSFTP {
			if err := pinHostKey(ctx, stderr, repo.Remote, o.getenv, o.ask, o.hostKey); err != nil {
				return err
			}
		}
		if _, err := o.check(ctx, *repo.Remote); err != nil {
			return signInError(t, err)
		}
		vol, remove, err := o.rclone(ctx, o.rcloneImage)
		if err != nil {
			return &output.Error{Exit: output.ExitError, Err: err, Message: "put rclone, which restic reaches the " + t.noun + " with, in a volume: " + err.Error(),
				Hint: "Check that Docker runs (docker info) and can pull images, then run it again. --rclone-image names another image."}
		}
		defer remove()
		volumes = []string{vol + ":" + backup.RcloneDir + ":ro"}
	}
	env := repo.Env()

	opts := strings.Fields(env["DOCK_RESTIC_OPTS"])
	delete(env, "DOCK_RESTIC_OPTS")

	opts = append(opts, "--no-lock")

	_, _ = fmt.Fprintf(stderr, "Opening the backup repository at %s...\n", t.where)
	reach, cancel := context.WithTimeout(ctx, fetchReachTimeout)
	var list bytes.Buffer
	errText, err := o.restic(reach, o.image, env, volumes, slices.Concat(opts, []string{"snapshots", "--tag", backup.ControlPlaneTag, "--latest", "1", "--json"}), &list)
	timedOut := reach.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		return resticError(t, errText, err, timedOut)
	}
	var snaps []resticSnapshot
	if err := json.Unmarshal(bytes.TrimSpace(list.Bytes()), &snaps); err != nil {
		return fmt.Errorf("read restic's list of snapshots: %w", err)
	}
	if len(snaps) == 0 {
		return &output.Error{
			Exit:    output.ExitNotFound,
			Message: "the repository at " + t.where + " opened, but it holds no control plane backup",
			Hint:    "Check the folder (" + t.folderVar + "): it must be the one the control plane backed up into, as its storage connection had it. A repository that only ever held one server's local backups has none.",
		}
	}
	snap := slices.MaxFunc(snaps, func(a, b resticSnapshot) int { return a.Time.Compare(b.Time) })
	if snap.ShortID == "" {
		snap.ShortID = shortID(snap.ID)
	}

	_, _ = fmt.Fprintf(stderr, "Fetching snapshot %s, taken %s...\n", snap.ShortID, snap.Time.Local().Format("2006-01-02 15:04 MST"))
	partial := path + ".partial"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(partial)
		return err
	}
	cw := &countWriter{w: f}
	if errText, err := o.restic(ctx, o.image, env, volumes, slices.Concat(opts, []string{"dump", snap.ID, "/" + backup.ControlPlaneFile}), cw); err != nil {
		return fail(resticError(t, errText, err, false))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	m, err := cpbackup.Verify(ctx, f)
	if err != nil {
		return fail(&output.Error{
			Exit:    output.ExitError,
			Message: fmt.Sprintf("snapshot %s came out of the repository, but its archive doesn't check out: %v", snap.ShortID, err),
			Hint:    "Nothing was written. Run it again; if it fails the same way, that backup is damaged: `restic snapshots --tag " + backup.ControlPlaneTag + "` lists older ones to dump by hand.",
			Err:     err,
		})
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(partial, path); err != nil {
		_ = os.Remove(partial)
		return err
	}
	_, _ = fmt.Fprintf(stderr, "Wrote %s (%s): snapshot %s, taken %s (%s) on %s, dock %s, schema %d.\n",
		path, bytesize(cw.n), snap.ShortID, snap.Time.Local().Format("2006-01-02 15:04 MST"), ago(snap.Time), m.Hostname, m.Version, m.Schema)
	_, _ = fmt.Fprintln(stderr, secretsWarning)
	return nil
}

// fetchTarget is how a fetch's errors name the repository and what to
// check: the bucket's variables, or the SFTP or WebDAV repository's.
type fetchTarget struct {
	where, noun, folderVar string
	reach, keys, folder    string
}

func targetOf(repo backup.Repo) fetchTarget {
	if r := repo.Remote; r != nil {
		noun, keys := "SFTP server", "Check the user in "+envRestoreRepository+" and "+envRestoreSFTPPass+" or "+envRestoreSFTPKey+"."
		if r.Kind == apitypes.StorageWebDAV {
			noun, keys = "WebDAV folder", "Check "+envRestoreDAVUser+" and "+envRestoreDAVPass+"."
		}
		return fetchTarget{
			where: repo.URL, noun: noun, folderVar: "the end of " + envRestoreRepository,
			reach:  "Check " + envRestoreRepository + " and that this server can reach it (DNS, firewall), then run it again.",
			keys:   keys,
			folder: "Check the folder at the end of " + envRestoreRepository + ": it must be the one the storage connection had.",
		}
	}
	return fetchTarget{
		where: strings.TrimPrefix(repo.URL, "s3:"), noun: "bucket", folderVar: envRestorePath,
		reach:  "Check " + envRestoreEndpoint + " and that this server can reach it (DNS, firewall), then run it again.",
		keys:   "Check " + envRestoreAccessKey + " and " + envRestoreSecretKey + ", that the keys may read the bucket, and " + envRestoreRegion + " if the store wants one.",
		folder: "Check the bucket and the folder (" + envRestoreBucket + ", " + envRestorePath + "): they must be the ones the storage connection had. If the bucket's name is right, try " + envRestorePathStyle + "=0.",
	}
}

func resticError(t fetchTarget, stderr string, err error, timedOut bool) error {
	tail := lastLines(stderr, 5)
	with := func(msg string) string {
		if tail == "" {
			return msg
		}
		return msg + ":\n" + tail
	}
	low := strings.ToLower(stderr)
	has := func(subs ...string) bool {
		return slices.ContainsFunc(subs, func(s string) bool { return strings.Contains(low, s) })
	}
	exit, exited := errors.AsType[*osexec.ExitError](err)
	switch {
	case errors.Is(err, osexec.ErrNotFound):
		return &output.Error{Exit: output.ExitNotFound, Err: err, Message: "docker is not installed; restic runs in a container",
			Hint: "Install Docker Engine (https://docs.docker.com/engine/install/), or use install.sh --restore-from-bucket, which installs it first."}
	case timedOut:
		return &output.Error{Exit: output.ExitUnreachable, Err: err, Message: with(fmt.Sprintf("the %s at %s didn't answer in %s", t.noun, t.where, fetchReachTimeout)), Hint: t.reach}
	case has("wrong password", "no key found"):
		return &output.Error{Exit: output.ExitAuth, Err: err, Message: with("the " + t.noun + " opened, but the repository password is wrong"),
			Hint: "Set " + envRestorePassword + " to the backup repository's password, the one kept outside the platform when backups were set up."}
	case has("access denied", "accessdenied", "invalidaccesskeyid", "signaturedoesnotmatch", "forbidden", "access key", "unable to authenticate", "401 unauthorized"):
		return &output.Error{Exit: output.ExitAuth, Err: err, Message: with("the " + t.noun + " at " + t.where + " refused the keys"), Hint: t.keys}
	case has("dial tcp", "no such host", "connection refused", "i/o timeout", "tls:", "x509"):
		return &output.Error{Exit: output.ExitUnreachable, Err: err, Message: with("can't reach the " + t.noun + " at " + t.where), Hint: t.reach}
	case has("repository does not exist", "is there a repository at", "nosuchbucket", "bucket does not exist", "directory not found", "object not found"):
		return &output.Error{Exit: output.ExitNotFound, Err: err, Message: with("there is no backup repository at " + t.where), Hint: t.folder}
	case exited && exit.ExitCode() == 125:
		return &output.Error{Exit: output.ExitError, Err: err, Message: with("docker couldn't run the restic image"),
			Hint: "Check that Docker runs (docker info) and can pull images, then run it again. --restic-image names another image."}
	}
	return &output.Error{Exit: output.ExitError, Err: err, Message: with("restic failed on the repository at " + t.where),
		Hint: "Fix what restic says above and run it again."}
}

func lastLines(s string, n int) string {
	var lines []string
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, "  "+l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func dockerArgs(image string, env map[string]string, volumes, args []string) []string {
	argv := []string{"run", "--rm"}
	for _, v := range volumes {
		argv = append(argv, "-v", v)
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		argv = append(argv, "-e", name)
	}
	return append(append(argv, image), args...)
}

func dockerEnv(env map[string]string) []string {
	out := os.Environ()
	for name, v := range env {
		out = append(out, name+"="+v)
	}
	return out
}

func dockerRestic(ctx context.Context, image string, env map[string]string, volumes, args []string, stdout io.Writer) (string, error) {
	cmd := osexec.CommandContext(ctx, "docker", dockerArgs(image, env, volumes, args)...)
	cmd.Env = dockerEnv(env)
	cmd.Stdout = stdout
	errTail := &tailWriter{max: 8 << 10}
	cmd.Stderr = errTail
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	err := cmd.Run()
	return errTail.String(), err
}

func dockerRclone(ctx context.Context, image string) (string, func(), error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	vol := "dock_fetch_rclone_" + hex.EncodeToString(b)
	docker := func(args ...string) error {
		out, err := osexec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("docker %s: %w: %s", args[0], err, lastLines(string(out), 3))
		}
		return nil
	}
	if err := docker("volume", "create", vol); err != nil {
		return "", nil, err
	}
	remove := func() { _ = osexec.Command("docker", "volume", "rm", "-f", vol).Run() }
	if err := docker("run", "--rm", "-v", vol+":"+backup.RcloneDir, "--entrypoint", "sh", image, "-c", backup.RcloneInstallScript); err != nil {
		remove()
		return "", nil, err
	}
	return vol, remove, nil
}

type tailWriter struct {
	max int
	buf []byte
}

// Write appends p, dropping the oldest bytes past max.
func (t *tailWriter) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// String is what was kept.
func (t *tailWriter) String() string { return string(t.buf) }
