package main

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/egress"
	"deskbox/internal/proto"
	"deskbox/internal/record"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

const (
	appURL      = "http://app.deskbox.test/"
	appHTTPSURL = "https://app.deskbox.test/"
	otherURL    = "http://other.deskbox.test/"
	typed       = "hello from deskbox"
)

// The stand-in page's text box, in screen coordinates at 1280x800.
var inputBox = []int{400, 314}

// demo runs the scripted session. With fps > 0 it also records it at that rate, from just after create to the end.
func demo(ctx context.Context, c *client.Client, out string, fps int) error {
	r := &report{Started: time.Now().UTC()}
	if err := c.WaitWarm(ctx, 1, 90*time.Second); err != nil {
		return err
	}
	cr, err := c.Create(ctx, session.Spec{Allow: []string{"app.deskbox.test"},
		Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}, URL: appURL})
	if err != nil {
		return err
	}
	id := cr.Session.ID
	defer c.Delete(ctx, id)
	r.add("create session", true, cr)
	// If the guest's DevTools pipe never worked, navigate would quietly type every URL; this makes that a failure.
	r.add("create opened the page over DevTools, not the keyboard", cr.Timing.DevTools, cr.Timing)
	var recording *record.Recorder
	if fps > 0 {
		cam := client.New(c.Base) // a client of its own: the recorder's screenshots are not the demo's actions
		recording = record.Start(ctx, func(ctx context.Context) ([]byte, error) {
			res, err := cam.Screenshot(ctx, id)
			return res.Image, err
		}, fps)
		c.OnAct = recording.Trace
		defer recording.Stop(out) // a run that fails part way keeps the recording of how it failed
	}

	var rec standin.Record
	loaded := poll(10*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.FirstVisits >= 1 })
	r.add("browser loaded the page through the proxy with the session credential", loaded && rec.Authorized >= 1, rec)
	// Look before clicking, as an agent would: wait until the text box is on screen.
	var shot client.Result
	painted := poll(20*time.Second, func() bool {
		s, err := c.Screenshot(ctx, id)
		if err != nil {
			return false
		}
		shot = s
		return showsPage(s.Image)
	})
	if !painted {
		save(out, "01-page.png", shot.Image)
		return fmt.Errorf("text box never painted")
	}
	r.add("screenshot", len(shot.Image) > 0, map[string]any{"bytes": len(shot.Image), "ms": shot.MS})
	if err := save(out, "01-page.png", shot.Image); err != nil {
		return err
	}

	// No click first: an agent may type straight away, so after create the page, not the address bar, must have the
	// keyboard. The stand-in page's text box has autofocus.
	if _, err := c.Act(ctx, id, proto.Action{Action: "type", Text: "hi"}); err != nil {
		return err
	}
	early := poll(5*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.Typed == "hi" })
	r.add("typing right after create, with no click, reached the page", early, map[string]any{"page_saw": rec.Typed})

	steps := []proto.Action{
		{Action: "mouse_move", Coordinate: []int{640, 600}},
		{Action: "left_click", Coordinate: inputBox},
		{Action: "key", Text: "ctrl+a"}, // replace the text typed above
		{Action: "type", Text: typed},
	}
	var ms []float64
	for _, a := range steps {
		res, err := c.Act(ctx, id, a)
		if err != nil {
			return err
		}
		ms = append(ms, res.MS)
	}
	got := poll(5*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.Typed == typed })
	r.add("typed text reached the page", got, map[string]any{"page_saw": rec.Typed, "action_ms": ms})
	cur, err := c.Act(ctx, id, proto.Action{Action: "cursor_position"})
	r.add("cursor_position after click", err == nil && len(cur.Cursor) == 2 && cur.Cursor[0] == inputBox[0], cur.Cursor)
	shot, _ = c.Screenshot(ctx, id)
	save(out, "02-typed.png", shot.Image)

	// Reload: the cookie the page set comes back, so the browser has state worth resetting.
	c.Act(ctx, id, proto.Action{Action: "key", Text: "F5"})
	poll(5*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.MaxVisits >= 1 })
	r.add("browser kept a cookie before reset", rec.MaxVisits >= 1, rec)
	time.Sleep(300 * time.Millisecond)
	shot, _ = c.Screenshot(ctx, id)
	save(out, "03-reloaded.png", shot.Image)

	// A host off the allowlist.
	c.Act(ctx, id, proto.Action{Action: "navigate", URL: otherURL})
	var denied bool
	poll(5*time.Second, func() bool {
		ev, _ := c.Egress(ctx, id)
		for _, e := range ev {
			if e.Host == "other.deskbox.test" && !e.Allowed {
				denied = true
			}
		}
		return denied
	})
	r.add("egress to a host off the allowlist was refused", denied, otherURL)
	time.Sleep(300 * time.Millisecond)
	shot, _ = c.Screenshot(ctx, id)
	save(out, "04-blocked.png", shot.Image)

	// Reset: a fresh sandbox, no cookie, no typed text, a new credential.
	if err := c.WaitWarm(ctx, 1, 60*time.Second); err != nil {
		return err
	}
	before := rec
	rs, err := c.Reset(ctx, id)
	if err != nil {
		return err
	}
	r.add("reset", rs.Session.Generation == 2 && rs.Session.Sandbox != cr.Session.Sandbox, rs)
	r.add("reset opened the page over DevTools, not the keyboard", rs.Timing.DevTools, rs.Timing)
	fresh := poll(10*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.FirstVisits > before.FirstVisits })
	r.add("after reset the page sees a first visit (cookie jar is empty)", fresh, map[string]any{"before": before, "after": rec})
	time.Sleep(500 * time.Millisecond)
	shot, _ = c.Screenshot(ctx, id)
	save(out, "05-after-reset.png", shot.Image)

	// HTTPS: the proxy terminates the browser's TLS to the credential host with a certificate from this sandbox's
	// own CA, which the browser trusts through its NSS store, and adds the credential inside.
	c.Act(ctx, id, proto.Action{Action: "navigate", URL: appHTTPSURL})
	https := poll(10*time.Second, func() bool { rec, _ = c.Standin(ctx, id); return rec.HTTPSAuthorized >= 1 })
	r.add("HTTPS page loaded through the proxy's TLS interception with the session credential", https, rec)
	time.Sleep(500 * time.Millisecond)
	shot, _ = c.Screenshot(ctx, id)
	save(out, "06-https.png", shot.Image)
	ev, _ := c.Egress(ctx, id)
	var tunnel, injected bool
	for _, e := range ev {
		if e.Host != "app.deskbox.test" || e.Port != 443 || !e.Intercepted || !e.Allowed || e.Reason != egress.OK {
			continue
		}
		tunnel = tunnel || e.Method == "CONNECT"
		injected = injected || e.Method == "GET" && e.Injected != ""
	}
	r.add("egress log: the HTTPS tunnel was intercepted and the credential added inside it", tunnel && injected,
		map[string]bool{"intercepted_connect": tunnel, "credential_inside": injected})

	r.add("egress log", true, ev)
	if recording != nil {
		// A failed Stop fails its check instead of returning early, so this run's demo.json is written and an older
		// run's never stays beside this run's files.
		st, err := recording.Stop(out)
		detail := struct {
			record.Stats
			Error string `json:"error,omitempty"`
		}{Stats: st}
		if err != nil {
			detail.Error = err.Error()
		}
		r.add("session recorded: recording.gif, trace.jsonl", err == nil && st.Frames > 1 && st.Steps > 0 &&
			!st.Truncated && st.StepsCut == 0, detail)
		gap := gapIntervals * 1000 / float64(st.FPS)
		r.add(fmt.Sprintf("recording held its rate: no gap over %.0f ms", gap), st.MaxGapMS <= gap,
			map[string]float64{"achieved_fps": st.AchievedFPS, "max_gap_ms": st.MaxGapMS})
	}
	return r.write(out + "/demo.json")
}

// gapIntervals is the longest a recording may go without a screenshot, in capture intervals. A screenshot waits
// behind any action in flight, so an action that holds the sandbox longer than this leaves a gap the GIF skips over.
const gapIntervals = 4

// showsPage is whether a screenshot shows the stand-in page's text box.
func showsPage(img []byte) bool { return dark(img, 41, inputBox[1]) }

// dark is whether the pixel at x, y of a PNG is near black: the text box's left border.
func dark(img []byte, x, y int) bool {
	m, err := png.Decode(bytes.NewReader(img))
	if err != nil {
		return false
	}
	r, g, b, _ := m.At(x, y).RGBA()
	return r < 0x4000 && g < 0x4000 && b < 0x4000
}
