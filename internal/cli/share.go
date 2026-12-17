package cli

import (
	"errors"
	"fmt"
	"time"

	"preview/internal/api"
)

// share ouvre le partage puis attend le lien, en affichant les étapes. Le
// mot de passe n'est donné qu'une fois : il s'affiche tout de suite.
func (c *cmd) share(root, dur, password string, noWait bool) int {
	resp, err := call("share", api.Request{Path: root, For: dur, Password: password})
	if err != nil {
		return c.fail(err, nil)
	}
	if !resp.OK {
		return c.fail(errors.New(resp.Error), nil)
	}
	sh := resp.Share
	pw := sh.Password
	if sh.Existing {
		if c.json {
			return c.printJSON(sh, true)
		}
		fmt.Fprintf(c.stderr, "preview : %s est déjà partagé. Pour un nouveau mot de passe ou une autre durée : `preview unshare`, puis `preview share`.\n", sh.ID)
		c.shareSummary(sh)
		return 0
	}
	if !c.json {
		fmt.Fprintf(c.stderr, "preview : partage de %s jusqu'au %s\n", sh.ID, localTime(sh.Until))
		fmt.Fprintf(c.stderr, "mot de passe : %s   (affiché une seule fois, garde-le)\n", pw)
	}
	if noWait {
		if c.json {
			return c.printJSON(sh, true)
		}
		fmt.Fprintln(c.stderr, "le lien arrive dans quelques minutes : `preview share` ou l'interface le montreront")
		return 0
	}
	step := ""
	deadline := time.Now().Add(25 * time.Minute)
	for sh.State == "preparing" && time.Now().Before(deadline) {
		if sh.Step != step && !c.json {
			step = sh.Step
			fmt.Fprintf(c.stderr, "  %s %s…\n", clock(time.Now()), step)
		}
		time.Sleep(2 * time.Second)
		r, err := call("shares", api.Request{Path: root})
		if err != nil {
			return c.fail(err, nil)
		}
		if r.Share == nil {
			return c.fail(errors.New("le partage a été coupé pendant sa préparation"), nil)
		}
		sh = r.Share
	}
	sh.Password = pw
	if c.json {
		return c.printJSON(sh, sh.State == "open")
	}
	if sh.State != "open" {
		msg := sh.Error
		if msg == "" {
			msg = "toujours en préparation après 25 minutes"
		}
		return c.fail(fmt.Errorf("partage en échec : %s", msg), nil)
	}
	c.shareSummary(sh)
	return 0
}

func (c *cmd) shareSummary(sh *api.Share) {
	switch sh.State {
	case "open":
		fmt.Fprintln(c.stdout, sh.URL)
	case "failed":
		fmt.Fprintln(c.stderr, "partage en échec :", sh.Error)
	default:
		fmt.Fprintf(c.stderr, "en préparation : %s\n", sh.Step)
	}
	if sh.Password != "" {
		fmt.Fprintln(c.stderr, "mot de passe :", sh.Password)
	}
	left := time.Until(sh.Until).Round(time.Minute)
	fmt.Fprintf(c.stderr, "expire le %s (dans %s)\n", localTime(sh.Until), fmtLeft(left))
	if sh.Commit != "" {
		v := "commit " + sh.Commit
		if sh.Dirty {
			v += " ; les modifications non commitées ne sont pas partagées"
		}
		fmt.Fprintln(c.stderr, "version :", v)
	}
	if sh.URLChanged {
		fmt.Fprintln(c.stderr, "attention : le lien a changé après un redémarrage du VPS, renvoie le nouveau")
	}
	if sh.Pages > 0 || sh.Refused > 0 {
		fmt.Fprintf(c.stderr, "visites : %d page(s) vue(s), %d essai(s) de mot de passe refusé(s)\n", sh.Pages, sh.Refused)
	}
}

func paris(t time.Time) time.Time {
	if loc, err := time.LoadLocation("Europe/Paris"); err == nil {
		return t.In(loc)
	}
	return t
}

func localTime(t time.Time) string { return paris(t).Format("02/01 à 15:04") }
func clock(t time.Time) string     { return paris(t).Format("15:04:05") }

func fmtLeft(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d j %d h", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%d h %02d", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%d min", int(d/time.Minute))
}

// shareStatus montre le partage de cette preview, sans rien ouvrir.
func (c *cmd) shareStatus(root string) int {
	r, err := call("shares", api.Request{Path: root})
	if err != nil {
		return c.fail(err, nil)
	}
	if c.json {
		return c.printJSON(r.Share, r.OK)
	}
	if !r.OK {
		return c.fail(errors.New(r.Error), nil)
	}
	if r.Share == nil {
		fmt.Fprintln(c.stderr, "aucun partage en cours")
		return 0
	}
	c.shareSummary(r.Share)
	return 0
}
