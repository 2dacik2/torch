package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestRealVersions reads every version Mojang lists and checks that this
// launcher can plan a Windows install of it. Run with TORCH_REAL=folder.
func TestRealVersions(t *testing.T) {
	root := os.Getenv("TORCH_REAL")
	if root == "" {
		t.Skip("TORCH_REAL is not set")
	}
	ctx := context.Background()
	s := store{root, platform{OS: "windows", Arch: "x86_64", Version: "10.0.19045"}}
	res, err := get(ctx, manifestURL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m manifest
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	var java map[string]map[string][]any
	if err := readJSON(ctx, file{URL: runtimesURL, Path: filepath.Join(root, "all.json")}, &java); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hosts, comps, types := map[string]int{}, map[string]int{}, map[string]int{}
	ch := make(chan manifestEntry)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range ch {
				v, err := s.loadVersion(ctx, e)
				if err != nil {
					t.Errorf("%s: %v", e.ID, err)
					continue
				}
				class, nat, _, err := s.libraryFiles(v)
				if err != nil {
					t.Errorf("%s: %v", e.ID, err)
				}
				c := component(v)
				mu.Lock()
				if v.ID != e.ID || v.Downloads["client"].URL == "" || v.AssetIndex.URL == "" || v.MainClass == "" || len(java["windows-x64"][c]) == 0 {
					t.Errorf("%s: incomplete (java %s, id %s)", e.ID, c, v.ID)
				}
				comps[c]++
				types[e.Type]++
				for _, f := range append(append(class, nat...), file{URL: v.Downloads["client"].URL}, file{URL: v.AssetIndex.URL}, file{URL: v.Logging["client"].File.URL}) {
					u, _ := url.Parse(f.URL)
					hosts[u.Host]++
				}
				if _, err := s.command(v, player{Name: "P", Demo: true}, 1024); err != nil {
					t.Errorf("%s: %v", e.ID, err)
				}
				mu.Unlock()
			}
		}()
	}
	for _, e := range m.Versions {
		ch <- e
	}
	close(ch)
	wg.Wait()
	t.Log(len(m.Versions), m.Latest, types, comps, hosts)
}
