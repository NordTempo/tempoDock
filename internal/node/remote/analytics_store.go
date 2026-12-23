package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/update"
)

// The node's side of the analytics store (ADR 0037): it runs the release's
// dock-analytics binary, which the control plane sends once per release
// (put-analytics-binary) when the node doesn't have it. The analytics and
// the trace store share it and start at the same time, so two sends of it
// may overlap: each is written to a file of its own, and files a crash
// left half-written go when the node starts.

var errNoAnalyticsBinary = errors.New("this server doesn't have the analytics store's binary yet")

const (
	analyticsBinaryPrefix = "dock-analytics-"

	analyticsPartialSuffix = ".partial"
)

func (n *Node) analyticsBinDir() string {
	return filepath.Join(n.DataDir, "analytics", "bin")
}

func (n *Node) analyticsBinary(sum string) string {
	return filepath.Join(n.analyticsBinDir(), analyticsBinaryPrefix+sum)
}

func (n *Node) analyticsStoreRoutes(mux *http.ServeMux) {
	mux.Handle("POST /v1/"+opRunAnalytics, unary(func(ctx context.Context, a analyticsStoreRequest) (empty, error) {
		return empty{}, n.ensureAnalyticsStore(ctx, a.Spec)
	}))

	mux.Handle("POST /v1/"+opEnsureAnalytics, unary(func(context.Context, json.RawMessage) (empty, error) {
		return empty{}, errors.New("this server runs the analytics store from the release's binary; update the control plane to its version")
	}))
	mux.Handle("POST /v1/"+opPutAnalyticsBinary, withLogs(func(_ context.Context, a putAnalyticsBinaryRequest, body io.Reader, _ io.Writer) (empty, error) {
		return empty{}, n.receiveAnalyticsBinary(a, body)
	}))
	mux.Handle("POST /v1/"+opRemoveAnalytics, unary(func(ctx context.Context, a storeKindRequest) (empty, error) {
		kind := node.StoreKind(a.Kind)
		if err := n.Runtime.RemoveAnalyticsStore(ctx, kind); err != nil || kind != node.StoreAnalytics || n.storeAnswers(ctx, node.StoreTraces) {
			return empty{}, err
		}
		return empty{}, os.RemoveAll(n.analyticsBinDir())
	}))

	mux.Handle("POST /v1/"+opStopAnalytics, unary(func(ctx context.Context, a storeKindRequest) (empty, error) {
		return empty{}, n.Runtime.StopAnalyticsStore(ctx, node.StoreKind(a.Kind))
	}))
}

func (n *Node) storeAnswers(ctx context.Context, kind node.StoreKind) bool {
	conn, err := n.Runtime.DialAnalyticsStore(ctx, kind)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (n *Node) removePartialBinaries() {
	partial, _ := filepath.Glob(filepath.Join(n.analyticsBinDir(), analyticsBinaryPrefix+"*"+analyticsPartialSuffix))
	for _, p := range partial {
		if err := os.Remove(p); err != nil {
			n.logger().Warn("remove a half-received analytics binary", "err", err)
		}
	}
}

func (n *Node) ensureAnalyticsStore(ctx context.Context, w wireAnalyticsStoreSpec) error {
	if !validSum(w.SHA256) {
		return fmt.Errorf("%q is not a SHA-256", w.SHA256)
	}
	bin := n.analyticsBinary(w.SHA256)
	if _, err := os.Stat(bin); errors.Is(err, fs.ErrNotExist) {
		return errNoAnalyticsBinary
	} else if err != nil {
		return err
	}
	if err := n.Runtime.EnsureAnalyticsStore(ctx, node.AnalyticsStoreSpec{Kind: node.StoreKind(w.Kind), Binary: bin, SHA256: w.SHA256, Token: w.Token, MemoryBytes: w.MemoryBytes}); err != nil {
		return err
	}
	entries, err := os.ReadDir(n.analyticsBinDir())
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(bin) && !strings.HasSuffix(e.Name(), analyticsPartialSuffix) {
			_ = os.Remove(filepath.Join(n.analyticsBinDir(), e.Name()))
		}
	}
	return nil
}

func (n *Node) receiveAnalyticsBinary(a putAnalyticsBinaryRequest, body io.Reader) error {
	if !validSum(a.SHA256) || a.Size <= 0 || a.Size > update.MaxAsset {
		return fmt.Errorf("an analytics binary needs a SHA-256 and a size of at most %d MB", update.MaxAsset>>20)
	}
	if err := os.MkdirAll(n.analyticsBinDir(), 0o755); err != nil {
		return err
	}
	dst := n.analyticsBinary(a.SHA256)
	f, err := os.CreateTemp(n.analyticsBinDir(), filepath.Base(dst)+".*"+analyticsPartialSuffix)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	h := sha256.New()
	got, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, a.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return fmt.Errorf("receive the analytics binary: %w", err)
	case got != a.Size:
		return fmt.Errorf("the analytics binary is %d bytes, not %d", got, a.Size)
	case hex.EncodeToString(h.Sum(nil)) != a.SHA256:
		return errors.New("the analytics binary doesn't match its SHA-256")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func validSum(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && strings.ToLower(s) == s
}
