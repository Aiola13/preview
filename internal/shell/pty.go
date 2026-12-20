// Package shell gère le shell de l'interface : un serveur tmux de dev, hors du
// daemon (il survit à son redémarrage), et un client tmux par onglet ouvert
// dans le navigateur, relié par un pseudo-terminal.
package shell

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// PTY est le côté maître d'un pseudo-terminal, où tourne un process.
type PTY struct {
	*os.File
	cmd *exec.Cmd
}

// Start lance cmd dans un nouveau pseudo-terminal de taille cols x rows, en
// tête de sa propre session (terminal de contrôle : le pseudo-terminal).
func Start(cmd *exec.Cmd, cols, rows int) (*PTY, error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var n int
	var ierr error
	// Control garde le descripteur non bloquant : Close interrompt une lecture.
	cerr := control(m, func(fd int) {
		if ierr = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); ierr != nil {
			return
		}
		n, ierr = unix.IoctlGetInt(fd, unix.TIOCGPTN)
	})
	if cerr != nil || ierr != nil {
		m.Close()
		return nil, fmt.Errorf("pseudo-terminal : %v %v", cerr, ierr)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		m.Close()
		return nil, err
	}
	p := &PTY{File: m, cmd: cmd}
	_ = p.Resize(cols, rows)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s, s, s
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	err = cmd.Start()
	s.Close() // le process garde sa copie ; à sa fin, la lecture du maître s'arrête
	if err != nil {
		m.Close()
		return nil, err
	}
	return p, nil
}

func control(f *os.File, fn func(fd int)) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	return rc.Control(func(fd uintptr) { fn(int(fd)) })
}

// Resize fixe la taille du terminal, bornée à des valeurs raisonnables.
func (p *PTY) Resize(cols, rows int) error {
	cols, rows = clamp(cols, 2, 500), clamp(rows, 1, 200)
	var err error
	cerr := control(p.File, func(fd int) {
		err = unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
	})
	if cerr != nil {
		return cerr
	}
	return err
}

// Close arrête le process (un client tmux : la session continue) et libère le terminal.
func (p *PTY) Close() error {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGHUP)
	}
	err := p.File.Close()
	if p.cmd.Process != nil {
		done := make(chan struct{})
		go func() { _ = p.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			_ = p.cmd.Process.Kill()
			<-done
		}
	}
	return err
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
