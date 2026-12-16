package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Storage connections (ADR 0034): S3-compatible buckets, SFTP servers and
// WebDAV folders defined once, by name, for what keeps data off the
// servers' disks (the registry's images, the backups).

func newStorageCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "storage",
		Short: "Storage connections: S3 buckets, SFTP servers, WebDAV folders (admin)",
		Long: `List the storage connections: S3-compatible buckets (AWS, Hetzner Object
Storage, Cloudflare R2, Backblaze B2, MinIO, Garage), SFTP servers and
WebDAV folders, defined once and used by what keeps data off the servers'
disks. Backups go to any kind after ` + "`dock backup move --storage NAME`" + `;
the registry keeps its images in a bucket after
` + "`dock registry migrate --to s3`" + `. Keys and passwords are never shown.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			list, err := get[[]apitypes.Storage](cmd.Context(), s, apiPrefix+"/storage")
			if err != nil {
				return err
			}
			return g.io.Print(list, func() error {
				if len(list) == 0 {
					g.io.Detail("No storage connections. Add one with `dock storage add`.")
					return nil
				}
				t := g.io.Table("name", "kind", "address", "details", "used by")
				for _, st := range list {
					t.Row(st.Name, string(st.Kind), storageAddress(st), storageDetails(st), orDash(strings.Join(st.UsedBy, ", ")))
				}
				return t.Flush()
			})
		},
	}
	cmd.AddCommand(newStorageAddCmd(g), newStorageSetCmd(g), newStorageRenameCmd(g), newStorageRemoveCmd(g))
	return cmd
}

func storageAddress(st apitypes.Storage) string {
	switch st.Kind {
	case apitypes.StorageSFTP:
		return st.User + "@" + st.Endpoint
	case apitypes.StorageWebDAV:
		return st.Endpoint
	default:
		return st.Endpoint + "/" + st.Bucket
	}
}

func storageDetails(st apitypes.Storage) string {
	switch st.Kind {
	case apitypes.StorageSFTP:
		return st.Auth + ", " + st.HostKey
	case apitypes.StorageWebDAV:
		return "user " + st.User
	default:
	}
	d := "path addressing"
	if !st.PathStyle {
		d = "host addressing"
	}
	if st.Region != "" {
		d = "region " + st.Region + ", " + d
	}
	return d
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func readSecret(g *globals, cmdline string) (string, error) {
	b, err := io.ReadAll(io.LimitReader(g.io.In, maxSecretInput))
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", usageError("read nothing from stdin", fmt.Sprintf("Pipe the secret in: `printf %%s \"$SECRET\" | %s`.", cmdline))
	}
	return secret, nil
}

// storageLogin fills an SFTP or WebDAV login from the add and set
// commands' flags: --sftp user@host[:port] or --webdav <url>, the
// password from stdin or the private key from a file.
type storageLogin struct {
	sftp, webdav, user, keyFile, hostKey string
	passwordStdin                        bool
}

func (l *storageLogin) flags(fs *pflag.FlagSet, adding bool) {
	if adding {
		fs.StringVar(&l.sftp, "sftp", "", "an SFTP server for backups: user@host or user@host:port")
		fs.StringVar(&l.webdav, "webdav", "", "a WebDAV folder for backups: its URL")
	}
	fs.StringVar(&l.user, "user", "", "the WebDAV (or SFTP) user")
	fs.BoolVar(&l.passwordStdin, "password-stdin", false, "read the SFTP or WebDAV password from stdin")
	fs.StringVar(&l.keyFile, "key-file", "", "sign in to the SFTP server with this private key (unencrypted)")
	fs.StringVar(&l.hostKey, "host-key", "", `pin the SFTP server's key ("ssh-ed25519 AAAA...") or its fingerprint ("SHA256:..."); default: asks about the one it shows`)
}

func (l *storageLogin) password(g *globals, cmdline string) (string, error) {
	if !l.passwordStdin {
		return "", nil
	}
	return readSecret(g, cmdline+" --password-stdin")
}

func (l *storageLogin) privateKey() (string, error) {
	if l.keyFile == "" {
		return "", nil
	}
	f, err := os.Open(l.keyFile)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	return string(b), err
}

// confirmHostKey asks the SFTP server of req for its host key, without
// signing in or sending a credential, and answers it once a person on the
// terminal says it is the server's; with no terminal it fails naming the
// fingerprint to pass.
func confirmHostKey(ctx context.Context, g *globals, s *session, req apitypes.CreateStorageRequest) (string, error) {
	req.Password, req.PrivateKey = "", ""
	check, err := send[apitypes.StorageCheck](ctx, s, http.MethodPost, apiPrefix+"/storage/check", req)
	if err != nil {
		return "", err
	}
	_, hash, _ := strings.Cut(check.Fingerprint, "SHA256:")
	short := "SHA256:" + hash
	if !g.io.Interactive {
		return "", usageError("the SFTP server shows host key "+check.Fingerprint+"; Dock signs in only once it is pinned",
			"Compare it with the one your provider publishes, then run it again with --host-key "+short+".")
	}
	if err := g.io.Confirm("The SFTP server shows host key "+check.Fingerprint+". Is it the server's (compare it with the one your provider publishes)?", "host-key "+short); err != nil {
		return "", err
	}
	return check.HostKey, nil
}

func newStorageAddCmd(g *globals) *cobra.Command {
	var req apitypes.CreateStorageRequest
	var login storageLogin
	pathStyle := true
	var secretStdin bool
	cmd := &cobra.Command{
		Use:   "add <name> (--endpoint <url> --bucket <bucket> ... | --sftp <user@host[:port]> ... | --webdav <url> ...)",
		Short: "Add a storage connection: an S3 bucket, SFTP server or WebDAV folder (admin)",
		Long: `Add a bucket in any S3-compatible store, an SFTP server or a WebDAV folder.
Dock lists the bucket, or signs in, before saving, so a mistake fails here.

A bucket's endpoint is the store's base URL, without the bucket. Path-style
addressing (https://endpoint/bucket) is the default and works everywhere;
--path-style=false puts the bucket in the host name.

An SFTP server signs Dock in with a password (--password-stdin) or a key
without a passphrase (--key-file), only once its host key is pinned: the
one --host-key gives (the key or its fingerprint), else the one it shows,
asked about on a terminal. Without a terminal (as with --password-stdin)
it stops and names the fingerprint to compare with your provider's and
pass. Backups go in a folder under the login directory.

A WebDAV folder takes its URL, --user and --password-stdin; backups go in
a folder under it. SFTP servers and WebDAV folders hold backups only; the
registry needs a bucket.`,
		Example: `  printf %s "$SECRET" | dock storage add hetzner --endpoint https://fsn1.your-objectstorage.com \
      --region fsn1 --bucket dock-images --access-key-id "$KEY_ID" --secret-access-key-stdin
  dock storage add storagebox --sftp u41233@u41233.your-storagebox.de:23 --key-file ~/.ssh/dock_backups
  printf %s "$APP_PASSWORD" | dock storage add nas --webdav https://nas.example.com/remote.php/dav/files/dock \
      --user dock --password-stdin`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			switch {
			case login.sftp != "" && login.webdav != "":
				return usageError("--sftp and --webdav exclude each other", "A connection is one kind: pick one.")
			case login.sftp != "":
				user, host, ok := cutLast(login.sftp, "@")
				if !ok || user == "" {
					return usageError("--sftp needs the user: user@host or user@host:port", "Like --sftp u41233@u41233.your-storagebox.de:23.")
				}
				req.Kind, req.User, req.Endpoint = apitypes.StorageSFTP, user, host
			case login.webdav != "":
				req.Kind, req.Endpoint, req.User = apitypes.StorageWebDAV, login.webdav, login.user
			default:
				if !secretStdin {
					return usageError("the secret access key is required", "Pipe it in with --secret-access-key-stdin; it never goes in an argument.")
				}
				secret, err := readSecret(g, "dock storage add ... --secret-access-key-stdin")
				if err != nil {
					return err
				}
				req.SecretAccessKey, req.PathStyle = secret, &pathStyle
			}
			if req.Kind != "" {
				pw, err := login.password(g, "dock storage add "+req.Name+" ...")
				if err != nil {
					return err
				}
				key, err := login.privateKey()
				if err != nil {
					return fmt.Errorf("read --key-file: %w", err)
				}
				req.Password, req.PrivateKey, req.HostKey = pw, key, login.hostKey
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			if req.Kind == apitypes.StorageSFTP && req.HostKey == "" {
				if req.HostKey, err = confirmHostKey(cmd.Context(), g, s, req); err != nil {
					return err
				}
			}
			st, err := send[apitypes.Storage](cmd.Context(), s, http.MethodPost, apiPrefix+"/storage", req)
			if err != nil {
				return err
			}
			return g.io.Print(st, func() error {
				switch st.Kind {
				case apitypes.StorageSFTP:
					g.io.Successf("Added storage %s: SFTP server %s", st.Name, storageAddress(st))
					g.io.Detail("Pinned its host key " + st.HostKey + ".")
				case apitypes.StorageWebDAV:
					g.io.Successf("Added storage %s: WebDAV folder %s", st.Name, st.Endpoint)
				default:
					g.io.Successf("Added storage %s: bucket %s at %s", st.Name, st.Bucket, st.Endpoint)
					g.io.Detail("Move the registry's images there with `dock registry migrate --to s3 --storage " + st.Name + "`.")
				}
				g.io.Detail("Send the backups there with `dock backup move --storage " + st.Name + "`.")
				return nil
			})
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&req.Endpoint, "endpoint", "", "the store's base URL, like https://fsn1.your-objectstorage.com")
	fs.StringVar(&req.Region, "region", "", "region to sign requests for (default us-east-1)")
	fs.StringVar(&req.Bucket, "bucket", "", "the bucket")
	fs.StringVar(&req.AccessKeyID, "access-key-id", "", "access key ID")
	fs.BoolVar(&secretStdin, "secret-access-key-stdin", false, "read the secret access key from stdin")
	fs.BoolVar(&pathStyle, "path-style", pathStyle, "address the bucket in the URL's path; false puts it in the host name")
	login.flags(fs, true)
	return cmd
}

func cutLast(s, sep string) (before, after string, found bool) {
	before, after, ok := strings.CutLast(s, sep)
	if !ok {
		return "", s, false
	}
	return before, after, true
}

func newStorageSetCmd(g *globals) *cobra.Command {
	var endpoint, region, bucket, accessKey string
	var pathStyle, secretStdin, trust bool
	var login storageLogin
	cmd := &cobra.Command{
		Use:   "set <name> [flags]",
		Short: "Change a storage connection: keys, passwords, host key, region (admin)",
		Long: `Change a storage connection. Flags left out stay as they are; the bucket is
listed again, or Dock signs in again, with the result. While something
keeps data in it, the endpoint, bucket and user stay (move the data with
` + "`dock registry migrate`" + ` or ` + "`dock backup move`" + `), and new keys for the
registry's bucket restart the registry for a second.

When an SFTP server's host key changed on purpose, --trust-host-key shows
the one it has now and pins it once you say yes (or give it with
--host-key); Dock signs in only after that.`,
		Example: `  printf %s "$NEW_SECRET" | dock storage set hetzner --access-key-id "$NEW_KEY_ID" --secret-access-key-stdin
  dock storage set storagebox --key-file ~/.ssh/dock_backups_2
  dock storage set storagebox --trust-host-key`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var req apitypes.UpdateStorageRequest
			fs := cmd.Flags()
			for name, v := range map[string]struct {
				src *string
				dst **string
			}{
				"endpoint": {&endpoint, &req.Endpoint}, "region": {&region, &req.Region},
				"bucket": {&bucket, &req.Bucket}, "access-key-id": {&accessKey, &req.AccessKeyID},
				"user": {&login.user, &req.User}, "host-key": {&login.hostKey, &req.HostKey},
			} {
				if fs.Changed(name) {
					*v.dst = v.src
				}
			}
			if fs.Changed("path-style") {
				req.PathStyle = &pathStyle
			}
			if secretStdin {
				secret, err := readSecret(g, "dock storage set "+args[0]+" --secret-access-key-stdin")
				if err != nil {
					return err
				}
				req.SecretAccessKey = &secret
			}
			if login.passwordStdin {
				pw, err := login.password(g, "dock storage set "+args[0])
				if err != nil {
					return err
				}
				req.Password = &pw
			}
			if login.keyFile != "" {
				key, err := login.privateKey()
				if err != nil {
					return fmt.Errorf("read --key-file: %w", err)
				}
				req.PrivateKey = &key
			}
			req.TrustHostKey = trust
			s, err := g.connect()
			if err != nil {
				return err
			}
			if trust && req.HostKey == nil {
				list, err := send[[]apitypes.Storage](cmd.Context(), s, http.MethodGet, apiPrefix+"/storage", nil)
				if err != nil {
					return err
				}
				i := slices.IndexFunc(list, func(st apitypes.Storage) bool { return st.Name == args[0] })
				if i < 0 || list[i].Kind != apitypes.StorageSFTP {
					return usageError("--trust-host-key is for an SFTP server", "List the storage connections with `dock storage`.")
				}
				ask := apitypes.CreateStorageRequest{Name: args[0], Kind: apitypes.StorageSFTP, Endpoint: list[i].Endpoint, User: list[i].User}
				if req.Endpoint != nil {
					ask.Endpoint = *req.Endpoint
				}
				if req.User != nil {
					ask.User = *req.User
				}
				key, err := confirmHostKey(cmd.Context(), g, s, ask)
				if err != nil {
					return err
				}
				req.HostKey = &key
			}
			st, err := send[apitypes.Storage](cmd.Context(), s, http.MethodPatch, apiPrefix+"/storage/"+url.PathEscape(args[0]), req)
			if err != nil {
				return err
			}
			return g.io.Print(st, func() error {
				g.io.Successf("Saved storage %s", st.Name)
				return nil
			})
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&endpoint, "endpoint", "", "the store's base URL")
	fs.StringVar(&region, "region", "", "region to sign requests for")
	fs.StringVar(&bucket, "bucket", "", "the bucket")
	fs.StringVar(&accessKey, "access-key-id", "", "access key ID")
	fs.BoolVar(&secretStdin, "secret-access-key-stdin", false, "read the secret access key from stdin")
	fs.BoolVar(&pathStyle, "path-style", true, "address the bucket in the URL's path; false puts it in the host name")
	fs.BoolVar(&trust, "trust-host-key", false, "pin the key the SFTP server shows now, after it changed")
	login.flags(fs, false)
	return cmd
}

func newStorageRenameCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <current> <new>",
		Short: "Rename a storage connection (admin)",
		Long:  `Rename a storage connection. What uses it (the registry, the backups) follows; nothing restarts and what it holds is untouched.`,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.connect()
			if err != nil {
				return err
			}
			req := apitypes.UpdateStorageRequest{Name: &args[1]}
			st, err := send[apitypes.Storage](cmd.Context(), s, http.MethodPatch, apiPrefix+"/storage/"+url.PathEscape(args[0]), req)
			if err != nil {
				return err
			}
			return g.io.Print(st, func() error {
				g.io.Successf("Renamed storage %s to %s", args[0], st.Name)
				return nil
			})
		},
	}
}

func newStorageRemoveCmd(g *globals) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a storage connection nothing uses (admin)",
		Long:  `Remove a storage connection. The bucket, server or folder and what is in it are left alone. Refused while the registry or the backups keep data in it.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				if err := g.io.Confirm(fmt.Sprintf("Remove storage connection %s? What it holds is left as it is.", args[0]), "yes"); err != nil {
					return err
				}
			}
			s, err := g.connect()
			if err != nil {
				return err
			}
			if err := del(cmd.Context(), s, apiPrefix+"/storage/"+url.PathEscape(args[0])); err != nil {
				return err
			}
			return g.io.Print(map[string]string{"removed": args[0]}, func() error {
				g.io.Successf("Removed storage connection %s", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}
