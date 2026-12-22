package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// crash is what the window tells about a game that closed with an error.
type crash struct {
	Seq    int    `json:"seq"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	Why    string `json:"why"`
	Fix    string `json:"fix"`
	Action string `json:"action"`           // what the main button does
	Memory int    `json:"memory,omitempty"` // for the "memory" action
	Detail string `json:"detail"`           // the error in the game's own words

	report string // the file with the full story
}

// evidence is what a crashed game leaves behind.
type evidence struct {
	report string // Minecraft's crash report, without the system details
	jvm    string // the beginning of Java's own crash file
	log    string // the end of the game's output
	exit   uint32
	path   string
}

const tailSize = 32 << 10

// collect reads the files that appeared since the game was started.
func collect(dir, logPath string, started time.Time, exit int) evidence {
	ev := evidence{exit: uint32(exit), path: logPath}
	// File times can be coarser than the clock.
	since := started.Add(-2 * time.Second)
	if p := newest(filepath.Join(dir, "hs_err_pid*.log"), since); p != "" {
		ev.jvm, ev.path = readPart(p, false), p
	}
	if p := newest(filepath.Join(dir, "crash-reports", "*.txt"), since); p != "" {
		ev.report, ev.path = readPart(p, false), p
		ev.report, _, _ = strings.Cut(ev.report, "-- System Details --")
	}
	ev.log = readPart(logPath, true)
	return ev
}

func newest(pattern string, since time.Time) (path string) {
	list, _ := filepath.Glob(pattern)
	for _, p := range list {
		if st, err := os.Stat(p); err == nil && st.ModTime().After(since) {
			path, since = p, st.ModTime()
		}
	}
	return path
}

func readPart(path string, end bool) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); end && err == nil && st.Size() > tailSize {
		f.Seek(-tailSize, io.SeekEnd)
	}
	b, _ := io.ReadAll(io.LimitReader(f, tailSize))
	return string(bytes.ToValidUTF8(b, []byte("?")))
}

// failed tells a crash from a normal exit. Newer versions show a window about
// the graphics card themselves and then leave as if all was well.
func (ev evidence) failed() bool {
	return ev.exit != 0 || ev.report != "" || ev.jvm != "" || has(ev.log, "WindowInitFailed")
}

func has(s string, any ...string) bool {
	for _, a := range any {
		if strings.Contains(s, a) {
			return true
		}
	}
	return false
}

var (
	exception = regexp.MustCompile(`(?m)(?:^|CDATA\[)(?:Exception in thread "[^"]*" |Caused by: )?((?:[a-z_$][\w$]*\.)+[A-Z][\w$]*(?:Error|Exception|Failed)\b.*)$`)
	describes = regexp.MustCompile(`(?m)^Description: (.+)$`)
	driverDLL = regexp.MustCompile(`(?i)\[(ig[\w]*icd\w*|igxelp\w*|nvoglv\w*|atio\w*|atig\w*|amdvlk\w*|amdxx\w*|opengl32|vulkan\w*)\.dll`)
)

// diagnose names the likeliest reason. The most trustworthy source that
// matches a known problem wins: the game's log is full of harmless errors,
// so it is only looked at when the crash reports say nothing.
func diagnose(ev evidence, id string, memoryMB int) crash {
	c := crash{ID: id, report: ev.path}
	found := false
	for _, text := range []string{ev.jvm, ev.report, ev.log} {
		if text != "" && explain(&c, text, memoryMB) {
			found = true
			break
		}
	}
	if !found {
		explainExit(&c, ev.exit)
	}
	for _, text := range []string{ev.report, ev.log} {
		if c.Detail != "" {
			break
		}
		if m := describes.FindStringSubmatch(text); m != nil {
			c.Detail = strings.TrimSpace(m[1])
		}
		if all := exception.FindAllStringSubmatch(text, -1); all != nil {
			m := all[0]
			if text == ev.log {
				m = all[len(all)-1] // what came last is what ended the game
			}
			c.Detail = strings.TrimPrefix(c.Detail+"\n"+strings.TrimSpace(m[1]), "\n")
		}
	}
	if r := []rune(c.Detail); len(r) > 400 {
		c.Detail = string(r[:400]) + "…"
	}
	return c
}

func explain(c *crash, s string, mem int) bool {
	set := func(title, why, fix, action string) bool {
		c.Title, c.Why, c.Fix, c.Action = title, why, fix, action
		return true
	}
	gb := func(mb int) string {
		return strings.Replace(strings.TrimSuffix(fmt.Sprintf("%.1f", float64(mb)/1024), ".0"), ".", ",", 1) + " ГБ"
	}
	switch {
	case has(s, "Could not reserve enough space", "insufficient memory for the Java Runtime", "Native memory allocation", "unable to create native thread", "unable to create new native thread", "Failed to commit", "Unable to allocate"):
		if less := clampMemory(max(2048, mem/2)); less < mem {
			c.Memory = less
			return set("Компьютеру не хватило памяти",
				fmt.Sprintf("Игре отведено %s, но столько свободной памяти сейчас нет.", gb(mem)),
				fmt.Sprintf("Закройте лишние программы и отведите игре %s.", gb(less)), "memory")
		}
		return set("Компьютеру не хватило памяти", "Свободной памяти слишком мало, чтобы запустить игру.",
			"Закройте браузер и другие программы, затем попробуйте ещё раз.", "retry")
	case has(s, "OutOfMemoryError"):
		if more := clampMemory(mem + 2048); more > mem {
			c.Memory = more
			return set("Игре не хватило памяти", fmt.Sprintf("Отведённых %s оказалось мало.", gb(mem)),
				fmt.Sprintf("Отведите игре %s.", gb(more)), "memory")
		}
		return set("Игре не хватило памяти", "Игра заняла всю отведённую память, а больше на этом компьютере дать нельзя.",
			"Уменьшите дальность прорисовки в настройках игры и уберите тяжёлые ресурспаки.", "retry")
	case has(s, "No space left on device", "not enough space on the disk", "Недостаточно места на диске"):
		return set("Закончилось место на диске", "Игре некуда записывать файлы.",
			"Освободите место или выберите в настройках Torch папку на другом диске.", "settings")
	case has(s, "No supported graphics backend", "Failed to create window", "Pixel format not accelerated", "Couldn't set pixel format", "does not appear to support OpenGL", "does not support OpenGL", "GLFW error 65542", "GLFW error 65543", "Could not create context", "No OpenGL context") || driverDLL.MatchString(s):
		return set("Не сработала видеокарта", "Игра не смогла начать рисовать картинку. Чаще всего виноват старый или неподходящий драйвер видеокарты.",
			"Обновите драйвер и перезагрузите компьютер. Если драйвер новый, попробуйте версию игры постарше.", "driver")
	case has(s, "Could not find or load main class", "UnsupportedClassVersionError", "Invalid or corrupt jarfile", "NoClassDefFoundError", "ClassNotFoundException", "ClassFormatError", "ZipException", "zip END header", "UnsatisfiedLinkError", "Could not create the Java Virtual Machine", "could not open `"):
		return set("Повреждены файлы игры", "Часть файлов пропала или испортилась. Так бывает после обрыва связи или из-за антивируса.",
			"Torch проверит все файлы и скачает испорченные заново. Миры не изменятся.", "repair")
	case has(s, "session.lock", "already locked", "being used by another process", "AccessDeniedException", "Access is denied"):
		return set("Файлы игры заняты", "Другая программа не даёт игре открыть её файлы. Обычно это вторая запущенная игра или антивирус.",
			"Закройте другие окна игры, добавьте папку Torch в исключения антивируса и попробуйте ещё раз.", "retry")
	case has(s, "Description: Exception ticking world", "Description: Ticking entity", "Description: Ticking block entity", "Description: Ticking player", "Description: Exception generating new chunk", "Description: Exception in server tick loop", "Failed to load level", "level.dat"):
		return set("Сломалось что-то в мире", "Ошибка случилась внутри мира, сама игра цела.",
			"Попробуйте открыть другой мир. Если вылетает только этот, скопируйте его папку из saves в надёжное место, прежде чем что-то с ней делать.", "folder")
	}
	return false
}

func explainExit(c *crash, code uint32) {
	switch code {
	case 0xC0000005, 0xC0000409, 0xC000001D:
		c.Title, c.Why = "Игра аварийно закрылась", "Windows остановила её из-за сбоя. Чаще всего так бывает из-за драйвера видеокарты."
		c.Fix, c.Action = "Обновите драйвер и перезагрузите компьютер.", "driver"
	case 0xC0000135, 0xC000007B, 0xC0000142:
		c.Title, c.Why = "Повреждены файлы игры", "Windows не нашла часть файлов, нужных для запуска."
		c.Fix, c.Action = "Torch проверит все файлы и скачает испорченные заново. Миры не изменятся.", "repair"
	default:
		c.Title, c.Why = "Игра закрылась с ошибкой", "Точную причину Torch не узнал."
		c.Fix, c.Action = "Начните с проверки файлов: испорченные скачаются заново, миры не изменятся. Если не поможет, откройте отчёт.", "repair"
	}
}

// brokenJava is for a Java that would not even start.
func brokenJava(id string, err error) crash {
	return crash{ID: id, Title: "Java не запустилась", Why: "Файл Java пропал или его не даёт открыть антивирус.",
		Fix: "Torch проверит все файлы и скачает недостающие. Если повторится, добавьте папку Torch в исключения антивируса.", Action: "repair", Detail: err.Error()}
}

func (a *app) setCrash(c crash) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.crashes++
	c.Seq = a.crashes
	a.crash = &c
}

func (a *app) openReport() error {
	a.mu.Lock()
	c := a.crash
	a.mu.Unlock()
	if c == nil || c.report == "" {
		return fmt.Errorf("отчёта нет")
	}
	return openFolder(c.report)
}
