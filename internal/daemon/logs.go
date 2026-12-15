package daemon

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"preview/internal/store"
)

// tailFile renvoie les n dernières lignes d'un fichier (lit au plus 1 Mo depuis la fin).
func tailFile(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const max = 1 << 20
	off := fi.Size() - max
	if off < 0 {
		off = 0
	}
	data := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(data, off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	data = bytes.TrimRight(data, "\n")
	if len(data) == 0 {
		return nil, nil
	}
	lines := bytes.Split(data, []byte("\n"))
	if off > 0 && len(lines) > 1 {
		lines = lines[1:] // première ligne coupée
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = string(l)
	}
	return out, nil
}

func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// logs envoie les dernières lignes du journal, puis la suite en direct avec follow=1.
// Un nouveau up ou reload remplace le fichier : on le rouvre depuis le début.
func (d *Daemon) logs(w http.ResponseWriter, r *http.Request) {
	path, err := cleanPath(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p, err := d.known(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	d.streamLogs(w, r, p, n, r.URL.Query().Get("follow") == "1")
}

// streamLogs envoie les n dernières lignes, puis la suite en direct si follow.
func (d *Daemon) streamLogs(w http.ResponseWriter, r *http.Request, p *store.Preview, n int, follow bool) {
	if n <= 0 {
		n = 100
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	lines, _ := tailFile(d.logPath(p), n)
	for _, l := range lines {
		io.WriteString(w, l+"\n")
	}
	if !follow {
		return
	}
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	lp := d.logPath(p)
	var f *os.File
	var ino uint64
	open := func(fromEnd bool) {
		if f != nil {
			f.Close()
			f = nil
		}
		nf, err := os.Open(lp)
		if err != nil {
			return
		}
		fi, _ := nf.Stat()
		ino = inode(fi)
		if fromEnd {
			nf.Seek(0, io.SeekEnd)
		}
		f = nf
	}
	open(true)
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	buf := make([]byte, 32<<10)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
		if f == nil {
			open(false)
			if f == nil {
				continue
			}
		}
		wrote := false
		for {
			k, err := f.Read(buf)
			if k > 0 {
				if _, werr := w.Write(buf[:k]); werr != nil {
					return
				}
				wrote = true
			}
			if err != nil {
				break
			}
		}
		if wrote && flusher != nil {
			flusher.Flush()
		}
		if fi, err := os.Stat(lp); err == nil && inode(fi) != ino {
			open(false) // nouveau journal après un up ou un reload
		}
	}
}
