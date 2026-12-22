package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type look struct {
	Theme  string `json:"theme"`
	Accent string `json:"accent"` // #rrggbb, or empty for the theme's own colour
	Dim    int    `json:"dim"`    // how much of the picture the theme's colour covers, in percent
}

var (
	themes       = []string{"coal", "light", "forest", "nether", "end"}
	defaultLook  = look{Theme: "coal", Dim: 40}
	colour       = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	pictureTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif", "image/bmp"}
)

const maxPicture = 25 << 20

func (l look) valid() bool {
	return slices.Contains(themes, l.Theme) && (l.Accent == "" || colour.MatchString(l.Accent)) && l.Dim >= 0 && l.Dim <= 90
}

func (a *app) picturePath() string { return filepath.Join(a.conf, "background") }

// pictureStamp changes with the picture; 0 means there is none.
func (a *app) pictureStamp() int64 {
	st, err := os.Stat(a.picturePath())
	if err != nil {
		return 0
	}
	return st.ModTime().UnixMilli()
}

func (a *app) savePicture(r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, maxPicture+1))
	if err != nil {
		return errors.New("не получилось прочитать картинку")
	}
	if len(b) > maxPicture {
		return errors.New("картинка слишком большая, нужна до 25 МБ")
	}
	if !slices.Contains(pictureTypes, http.DetectContentType(b)) {
		return errors.New("это не картинка: подойдут PNG, JPG, WebP, GIF и BMP")
	}
	return writeAtomic(a.picturePath(), b)
}

func (a *app) setLook(l look) error {
	l.Accent = strings.ToLower(l.Accent)
	if !l.valid() {
		return errors.New("такого оформления нет")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.settings.Look = l
	return a.saveSettings()
}
