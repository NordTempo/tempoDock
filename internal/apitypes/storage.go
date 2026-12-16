package apitypes

import "time"

// StorageKind is what a storage connection reaches: an S3-compatible
// bucket, an SFTP server or a WebDAV folder. Only backups take the last
// two; the registry and point-in-time restore need a bucket.
type StorageKind string

const (
	StorageS3     StorageKind = "s3"
	StorageSFTP   StorageKind = "sftp"
	StorageWebDAV StorageKind = "webdav"
)

// Storage is a storage connection (ADR 0034): an S3-compatible bucket, an
// SFTP server or a WebDAV folder, defined once and used by what keeps
// data off the servers' disks (the registry's images, the backups). Its
// keys and passwords are never returned.
type Storage struct {
	Name string      `json:"name" example:"hetzner-images"`
	Kind StorageKind `json:"kind" enum:"s3,sftp,webdav"`
	// Endpoint is the bucket store's base URL (s3), host:port (sftp) or
	// the folder's URL (webdav).
	Endpoint string `json:"endpoint" example:"https://fsn1.your-objectstorage.com"`
	// Region signs requests; empty is us-east-1, which most S3-compatible
	// stores accept.
	Region string `json:"region"`
	Bucket string `json:"bucket" example:"dock-images"`
	// PathStyle addresses the bucket in the URL's path
	// (https://endpoint/bucket) instead of its host.
	PathStyle bool `json:"path_style"`
	// User signs in to an SFTP server or WebDAV folder.
	User string `json:"user,omitempty"`
	// Auth is how Dock signs in to an SFTP server: "password" or "key".
	Auth string `json:"auth,omitempty" enum:"password,key"`
	// HostKey is the SFTP server's pinned key, as its SHA256 fingerprint.
	HostKey string `json:"host_key,omitempty" example:"ED25519 SHA256:x9LqJr2c0bq1hQ+u8m3HkT0p5sVwZbYk4aXo1dTf0"`
	// UsedBy names what keeps data in it: "registry", "backups".
	UsedBy    []string  `json:"used_by"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

// CreateStorageRequest adds a storage connection. Dock checks that it can
// list the bucket, or sign in to the SFTP server or WebDAV folder, before
// saving it.
type CreateStorageRequest struct {
	Name string `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$"`
	// Kind defaults to s3.
	Kind            StorageKind `json:"kind,omitempty" enum:"s3,sftp,webdav"`
	Endpoint        string      `json:"endpoint" doc:"s3: the store's base URL, without the bucket; sftp: host or host:port; webdav: the folder's URL" example:"https://fsn1.your-objectstorage.com"`
	Region          string      `json:"region,omitempty" doc:"s3: empty signs as us-east-1"`
	Bucket          string      `json:"bucket,omitempty" doc:"s3 only"`
	PathStyle       *bool       `json:"path_style,omitempty" doc:"s3: address the bucket in the path (https://endpoint/bucket); default true, which every S3-compatible store accepts"`
	AccessKeyID     string      `json:"access_key_id,omitempty" doc:"s3 only"`
	SecretAccessKey string      `json:"secret_access_key,omitempty" doc:"s3 only"`
	User            string      `json:"user,omitempty" doc:"sftp and webdav"`
	Password        string      `json:"password,omitempty" doc:"sftp (or private_key) and webdav"`
	// PrivateKey is an unencrypted OpenSSH or PEM private key.
	PrivateKey string `json:"private_key,omitempty" doc:"sftp: an unencrypted OpenSSH or PEM key, in place of a password"`
	// HostKey pins the SFTP server's key: the key ("ssh-ed25519 AAAA...")
	// or its SHA256 fingerprint. Adding an SFTP server needs it, so Dock
	// never signs in to a key nobody confirmed; checking without it
	// answers the one the server shows.
	HostKey string `json:"host_key,omitempty" doc:"sftp: the server's key (as in known_hosts without the host) or its SHA256 fingerprint; required to add one: check shows the key the server has"`
}

// UpdateStorageRequest changes a storage connection. Fields that aren't
// set stay as they are. While something keeps data in it, only the name,
// region, addressing and credentials can change.
type UpdateStorageRequest struct {
	// Name renames the connection; what uses it follows.
	Name            *string `json:"name,omitempty" pattern:"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$"`
	Endpoint        *string `json:"endpoint,omitempty"`
	Region          *string `json:"region,omitempty"`
	Bucket          *string `json:"bucket,omitempty"`
	PathStyle       *bool   `json:"path_style,omitempty"`
	AccessKeyID     *string `json:"access_key_id,omitempty"`
	SecretAccessKey *string `json:"secret_access_key,omitempty"`
	User            *string `json:"user,omitempty"`
	// Password and PrivateKey replace how Dock signs in to an SFTP
	// server: setting one clears the other.
	Password   *string `json:"password,omitempty"`
	PrivateKey *string `json:"private_key,omitempty"`
	// HostKey pins another SFTP host key: the key or its fingerprint.
	HostKey *string `json:"host_key,omitempty"`
	// TrustHostKey re-pins the SFTP host key after it changed, to
	// HostKey, which must come with it: the key or its fingerprint, as
	// POST /storage/check shows it.
	TrustHostKey bool `json:"trust_host_key,omitempty"`
}

// StorageCheck is what checking a storage connection found before saving
// it: an SFTP server's key, asked of it without signing in, to confirm by
// sending it back when adding it.
type StorageCheck struct {
	// HostKey is the key the SFTP server showed ("ssh-ed25519 AAAA..."),
	// to send back as the new connection's host_key.
	HostKey string `json:"host_key,omitempty"`
	// Fingerprint is HostKey's SHA256 fingerprint, to compare with the
	// one the provider publishes.
	Fingerprint string `json:"fingerprint,omitempty" example:"ED25519 SHA256:x9LqJr2c0bq1hQ+u8m3HkT0p5sVwZbYk4aXo1dTf0"`
}
