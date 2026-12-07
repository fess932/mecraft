package main

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The GTNH site lists every pack; downloads.gtnewhorizons.com has no index.
var releasePages = []string{
	"https://www.gtnewhorizons.com/downloads/",
	"https://www.gtnewhorizons.com/version-history/",
}

// Prism/MultiMC packs, stable and betas/: GT_New_Horizons_<version>_<Java_17-26|Java_8>.zip
var reRelease = regexp.MustCompile(`https://downloads\.gtnewhorizons\.com/Multi_mc_downloads/(?:betas/)?GT_New_Horizons_(\d+\.\d+\.\d+[^_"'\s<>]*)_(Java_[0-9][0-9-]*)\.zip`)

type release struct {
	ver    version
	flavor string // Java_17-26, Java_8
	url    string
}

func (r release) java17() bool { return strings.HasPrefix(r.flavor, "Java_17") }

func fetchReleases() ([]release, error) {
	seen := map[string]bool{}
	var out []release
	var lastErr error
	for _, page := range releasePages {
		body, err := httpGet(page)
		if err != nil {
			lastErr = err
			continue
		}
		for _, m := range reRelease.FindAllStringSubmatch(string(body), -1) {
			if seen[m[0]] {
				continue
			}
			seen[m[0]] = true
			v, ok := parseVersion(m[1])
			if !ok {
				continue
			}
			out = append(out, release{ver: v, flavor: m[2], url: m[0]})
		}
	}
	if len(out) == 0 {
		if lastErr != nil {
			return nil, fmt.Errorf("не удалось получить список версий с gtnewhorizons.com: %w", lastErr)
		}
		return nil, fmt.Errorf("на gtnewhorizons.com не нашлось ни одной сборки для Prism/MultiMC")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ver.less(out[j].ver) })
	return out, nil
}

// findRelease returns the pack for exactly this version and Java flavour.
func findRelease(rs []release, v version, java17 bool) (release, bool) {
	for _, r := range rs {
		if r.ver.equal(v) && r.java17() == java17 {
			return r, true
		}
	}
	return release{}, false
}

// pickTarget chooses what to update to: the newest release (or pre-release
// with beta) that does not skip a minor version, since GTNH must be updated
// one minor version at a time with the world loaded in between.
func pickTarget(rs []release, cur version, java17, beta bool) (release, bool, error) {
	var best *release
	var newest *release
	for i := range rs {
		r := &rs[i]
		if r.java17() != java17 || !cur.less(r.ver) {
			continue
		}
		if r.ver.pre() && !beta {
			continue
		}
		if newest == nil || newest.ver.less(r.ver) {
			newest = r
		}
		if r.ver.major() != cur.major() || r.ver.minor() > cur.minor()+1 {
			continue
		}
		if best == nil || best.ver.less(r.ver) {
			best = r
		}
	}
	if best == nil {
		if newest != nil {
			return release{}, false, fmt.Errorf("новая версия %s слишком далеко от %s, а промежуточной на сайте нет", newest.ver, cur)
		}
		return release{}, false, nil
	}
	return *best, newest != nil && !newest.ver.equal(best.ver), nil
}

func httpGet(url string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	c := &http.Client{Timeout: 60 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

const userAgent = "Mozilla/5.0 (gtnhupdate)"

// download fetches url into dir, reusing a complete earlier download and
// resuming a partial one.
func download(url, dir, label string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, path.Base(url))
	part := dst + ".part"

	size := int64(-1)
	if req, err := http.NewRequest("HEAD", url, nil); err == nil {
		req.Header.Set("User-Agent", userAgent)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				size = resp.ContentLength
			}
		}
	}
	if st, err := os.Stat(dst); err == nil && (size < 0 || st.Size() == size) && zipOK(dst) {
		fmt.Fprintf(os.Stderr, "  %s %s %s\n", green("✓"), padRight(label, 22), dim("уже скачан: "+dst))
		return dst, nil
	}

	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		have = 0
		flags |= os.O_TRUNC
	default:
		return "", fmt.Errorf("%s: %s", url, resp.Status)
	}
	total := size
	if total < 0 {
		total = have + resp.ContentLength
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", err
	}
	b := newBar(label, total, true)
	b.Set(have)
	_, err = io.Copy(io.MultiWriter(f, b), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintln(os.Stderr)
		return "", fmt.Errorf("скачивание прервалось (перезапустите — докачает): %w", err)
	}
	b.Done()
	if !zipOK(part) {
		os.Remove(part)
		return "", fmt.Errorf("скачанный архив битый, запустите ещё раз")
	}
	return dst, os.Rename(part, dst)
}

func zipOK(p string) bool {
	r, err := zip.OpenReader(p)
	if err != nil {
		return false
	}
	r.Close()
	return true
}

// version is a GTNH version such as 2.9.2, 2.9.0-RC-2, 2.8.0-rc-1, 2.5.0-RC1.
type version struct {
	raw  string
	nums [3]int
	tail []string // pre-release parts, lowercased: ["rc", "2"]
}

var reVersion = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:[-_.]?(.*))?$`)

func parseVersion(s string) (version, bool) {
	m := reVersion.FindStringSubmatch(s)
	if m == nil {
		return version{}, false
	}
	v := version{raw: s}
	for i := 0; i < 3; i++ {
		v.nums[i], _ = strconv.Atoi(m[i+1])
	}
	// Split "RC-2", "rc-1", "RC1", "beta-3" into letter and digit runs.
	var cur []rune
	digit := false
	flush := func() {
		if len(cur) > 0 {
			v.tail = append(v.tail, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	for _, r := range m[4] {
		switch {
		case unicode.IsDigit(r):
			if !digit {
				flush()
			}
			digit = true
			cur = append(cur, r)
		case unicode.IsLetter(r):
			if digit {
				flush()
			}
			digit = false
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return v, true
}

func (v version) String() string { return v.raw }
func (v version) major() int     { return v.nums[0] }
func (v version) minor() int     { return v.nums[1] }
func (v version) pre() bool      { return len(v.tail) > 0 }

func (v version) less(w version) bool { return v.cmp(w) < 0 }
func (v version) equal(w version) bool {
	return v.cmp(w) == 0
}

func (v version) cmp(w version) int {
	for i := 0; i < 3; i++ {
		if v.nums[i] != w.nums[i] {
			return sign(v.nums[i] - w.nums[i])
		}
	}
	// A release sorts after its pre-releases.
	switch {
	case !v.pre() && !w.pre():
		return 0
	case !v.pre():
		return 1
	case !w.pre():
		return -1
	}
	for i := 0; i < len(v.tail) && i < len(w.tail); i++ {
		a, b := v.tail[i], w.tail[i]
		ai, aerr := strconv.Atoi(a)
		bi, berr := strconv.Atoi(b)
		switch {
		case aerr == nil && berr == nil:
			if ai != bi {
				return sign(ai - bi)
			}
		case a != b:
			// beta < pre < rc, alphabetically.
			return strings.Compare(a, b)
		}
	}
	return sign(len(v.tail) - len(w.tail))
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
