package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var (
	kernel32     = windows.NewLazySystemDLL("kernel32.dll")
	globalMemory = kernel32.NewProc("GlobalMemoryStatusEx")
)

func main() {
	if !onlyOne() {
		message("Torch уже открыт.")
		return
	}
	a, err := newApp(filepath.Join(os.Getenv("APPDATA"), "TorchLauncher"))
	if err != nil {
		message(err.Error())
		return
	}
	url, err := a.serve()
	if err != nil {
		message(err.Error())
		return
	}
	data := filepath.Join(os.Getenv("LOCALAPPDATA"), "TorchLauncher", "WebView2")
	var w webview2.WebView
	if v, err := webviewloader.GetInstalledVersion(); err == nil && v != "" && os.MkdirAll(data, 0o755) == nil {
		w = webview2.NewWithOptions(webview2.WebViewOptions{
			AutoFocus: true,
			DataPath:  data,
			WindowOptions: webview2.WindowOptions{
				Title: "Torch", Width: 1080, Height: 720, IconId: 1, Center: true,
			},
		})
	}
	if w == nil {
		// No WebView2 on this computer: the same page works in a browser.
		if err := openURL(url); err != nil {
			message(err.Error())
			return
		}
		a.waitUnused()
		return
	}
	defer w.Destroy()
	a.window = uintptr(w.Window())
	a.quit = func() { w.Dispatch(w.Terminate) }
	w.SetSize(820, 560, webview2.HintMin)
	w.Navigate(url)
	w.Run()
}

// onlyOne reports whether no other Torch is open. After an update the
// previous one may still be closing, so it is given some time.
func onlyOne() bool {
	name, _ := windows.UTF16PtrFromString("TorchLauncherSingleInstance")
	tries := 1
	if slices.Contains(os.Args[1:], restartFlag) {
		tries = 50
	}
	for i := range tries {
		if i > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		h, err := windows.CreateMutex(nil, false, name)
		if err != windows.ERROR_ALREADY_EXISTS {
			return true
		}
		windows.CloseHandle(h)
	}
	return false
}

func message(s string) {
	text, _ := windows.UTF16PtrFromString(s)
	title, _ := windows.UTF16PtrFromString("Torch")
	windows.MessageBox(0, text, title, windows.MB_ICONINFORMATION)
}

func osVersion() string {
	v := windows.RtlGetVersion()
	return fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}

func totalMemoryMB() int {
	var m struct {
		length, load                                                  uint32
		totalPhys, availPhys, totalPage, availPage, totalVirt, availV uint64
		ext                                                           uint64
	}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, _ := globalMemory.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 4096
	}
	return int(m.totalPhys >> 20)
}

// alive reports whether the process is still the one started at that time:
// Windows gives the numbers of closed programs to new ones.
func alive(pid int, started time.Time) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return false
	}
	if d := time.Unix(0, created.Nanoseconds()).Sub(started); d < -time.Minute || d > time.Minute {
		return false
	}
	r, err := windows.WaitForSingleObject(h, 0)
	return err == nil && r == uint32(windows.WAIT_TIMEOUT)
}

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func take(b windows.DataBlob) []byte {
	out := append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
	windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return out
}

// protect encrypts with a key that only this Windows user has.
func protect(b []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(out), nil
}

func unprotect(b []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(out), nil
}

func shellOpen(target string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	t, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, t, nil, nil, windows.SW_SHOWNORMAL)
}

func openURL(u string) error    { return shellOpen(u) }
func openFolder(d string) error { return shellOpen(d) }

func officialDir() string { return filepath.Join(os.Getenv("APPDATA"), ".minecraft") }

func officialRunning() bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{}
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		switch windows.UTF16ToString(e.ExeFile[:]) {
		case "MinecraftLauncher.exe", "Minecraft.exe":
			return true
		}
	}
	return false
}

func openOfficial() error {
	for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles")} {
		p := filepath.Join(root, "Minecraft Launcher", "MinecraftLauncher.exe")
		if _, err := os.Stat(p); err == nil {
			return shellOpen(p)
		}
	}
	cmd := exec.Command("explorer.exe", `shell:AppsFolder\Microsoft.4297127D64EC6_8wekyb3d8bbwe!Minecraft`)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}
