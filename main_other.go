//go:build !windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// Outside Windows the launcher runs as a local page, mostly for development.
func main() {
	root := os.Getenv("TORCH_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal(err)
		}
		root = filepath.Join(home, ".torch-launcher")
	}
	a, err := newApp(root)
	if err != nil {
		log.Fatal(err)
	}
	url, err := a.serve()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(url)
	a.waitUnused()
}

func osVersion() string                  { return "" }
func totalMemoryMB() int                 { return 8192 }
func protect(b []byte) ([]byte, error)   { return b, nil }
func unprotect(b []byte) ([]byte, error) { return b, nil }

func alive(pid int, started time.Time) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

func openURL(u string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}
func openFolder(d string) error { return openURL(d) }

func officialDir() string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "minecraft")
	}
	return filepath.Join(home, ".minecraft")
}
func officialRunning() bool { return false }
func openOfficial() error   { return exec.Command("minecraft-launcher").Start() }
