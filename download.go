package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	MaxIdleConnsPerHost:   workers,
	ForceAttemptHTTP2:     true,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	IdleConnTimeout:       60 * time.Second,
}}

const (
	workers      = 16
	stallTimeout = 45 * time.Second
)

// file is one thing to have on disk: where it goes and how to check it.
type file struct {
	URL, Path, SHA1 string
	Size            int64
	Exec            bool
}

type progress struct {
	Stage       string
	Done, Total atomic.Int64
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// present reports whether f is on disk. A full check also compares the hash.
func (f file) present(full bool) bool {
	st, err := os.Stat(f.Path)
	if err != nil || !st.Mode().IsRegular() || (f.Size > 0 && st.Size() != f.Size) {
		return false
	}
	if full && f.SHA1 != "" {
		sum, err := hashFile(f.Path)
		return err == nil && sum == f.SHA1
	}
	return true
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("сервер ответил %d", int(e)) }

// Older version files name Mojang's previous hosts. The same files, under the
// same paths, are on the current ones.
var currentHosts = strings.NewReplacer(
	"https://launcher.mojang.com/", "https://piston-data.mojang.com/",
	"https://launchermeta.mojang.com/", "https://piston-meta.mojang.com/",
)

func get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", currentHosts.Replace(url), nil)
	if err != nil {
		return nil, err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, statusError(res.StatusCode)
	}
	return res, nil
}

// watchdog cancels the transfer when no bytes arrive for stallTimeout.
type watchdog struct {
	r io.Reader
	t *time.Timer
	n *atomic.Int64
	c int64
}

func (w *watchdog) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	w.t.Reset(stallTimeout)
	w.n.Add(int64(n))
	w.c += int64(n)
	return n, err
}

func fetchOnce(ctx context.Context, f file, done *atomic.Int64) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(stallTimeout, cancel)
	defer timer.Stop()
	res, err := get(ctx, f.URL)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	tmp := f.Path + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := &watchdog{r: res.Body, t: timer, n: done}
	defer func() {
		out.Close()
		if err != nil {
			os.Remove(tmp)
			done.Add(-w.c)
		}
	}()
	h := sha1.New()
	if _, err = io.Copy(io.MultiWriter(out, h), w); err != nil {
		return err
	}
	if f.SHA1 != "" && hex.EncodeToString(h.Sum(nil)) != f.SHA1 {
		return errors.New("файл скачался повреждённым")
	}
	if err = out.Close(); err != nil {
		return err
	}
	if f.Exec {
		if err = os.Chmod(tmp, 0o755); err != nil {
			return err
		}
	}
	return os.Rename(tmp, f.Path)
}

func fetch(ctx context.Context, f file, done *atomic.Int64) error {
	var err error
	for try := 0; try < 4; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(try*try) * time.Second):
			}
		}
		if err = fetchOnce(ctx, f, done); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var se statusError
		if errors.As(err, &se) && (se == 404 || se == 403) {
			break
		}
	}
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, context.Canceled) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("связь прервалась. Проверьте интернет и нажмите ещё раз: скачанное не пропадёт")
	}
	return fmt.Errorf("не удалось скачать %s: %w", filepath.Base(f.Path), err)
}

// fetchAll makes every file present. The same path may be listed twice
// (many assets share one hash), so paths are deduplicated first.
func fetchAll(ctx context.Context, files []file, full bool, p *progress) error {
	seen := map[string]bool{}
	var uniq []file
	for _, f := range files {
		if !seen[f.Path] {
			seen[f.Path] = true
			uniq = append(uniq, f)
			p.Total.Add(f.Size)
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ch := make(chan file)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range ch {
				if ctx.Err() != nil {
					continue
				}
				if f.present(full) {
					p.Done.Add(f.Size)
				} else if err := fetch(ctx, f, &p.Done); err != nil {
					cancel(err)
				}
			}
		}()
	}
	for _, f := range uniq {
		ch <- f
	}
	close(ch)
	wg.Wait()
	return context.Cause(ctx)
}

// readJSON makes f present and decodes it.
func readJSON(ctx context.Context, f file, v any) error {
	if !f.present(true) {
		var n atomic.Int64
		if err := fetch(ctx, f, &n); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
