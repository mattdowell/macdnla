package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

type status struct {
	App       string `json:"app"`
	Version   string `json:"version"`
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	Address   string `json:"address"`
	Videos    int    `json:"videos"`
	Audio     int    `json:"audio"`
	Images    int    `json:"images"`
	Folders   int    `json:"folders"`
	ScannedAt int64  `json:"scanned_at"`
	AppMode   bool   `json:"app_mode"`
	Error     string `json:"error,omitempty"`
}

func (a *app) status() status {
	folder, c, scannedAt := a.lib.Stats()
	return status{
		App:       appName,
		Version:   appVersion,
		Name:      a.name,
		Folder:    folder,
		Address:   a.baseURL + "/",
		Videos:    c.Videos,
		Audio:     c.Audio,
		Images:    c.Images,
		Folders:   c.Folders,
		ScannedAt: scannedAt.Unix(),
		AppMode:   a.appMode,
		Error:     a.errorMessage(),
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func methodNotAllowed(w http.ResponseWriter) {
	w.Header().Set("Allow", "POST")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// trustedUIRequest blocks cross-site form posts to the local API. Browsers do
// not let other origins set custom headers without a CORS preflight, which this
// server never grants.
func trustedUIRequest(r *http.Request) bool {
	return r.Header.Get("X-MacDLNA") == "1"
}

func jsonError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, indexHTML)
}

func (a *app) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.status())
}

func (a *app) handlePick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !trustedUIRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	path, cancelled, err := pickFolder(r.Context())
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err)
		return
	}
	if cancelled {
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
		return
	}
	if err := a.setFolder(path, true); err != nil {
		jsonError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, a.status())
}

func (a *app) handleSetFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !trustedUIRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err)
		return
	}
	path := strings.TrimSpace(string(body))
	if path == "" {
		jsonError(w, http.StatusBadRequest, errors.New("enter a folder path"))
		return
	}
	if err := a.setFolder(path, true); err != nil {
		jsonError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, a.status())
}

func (a *app) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !trustedUIRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := a.refresh(); err != nil {
		jsonError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, a.status())
}

func (a *app) handleQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !trustedUIRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	go func() {
		time.Sleep(250 * time.Millisecond) // let the response reach the browser
		a.quitFromUI()
	}()
}

// pickFolder shows the native macOS folder chooser. It is the only
// platform-specific piece of the UI.
func pickFolder(parent context.Context) (string, bool, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	defer cancel()

	script := `POSIX path of (choose folder with prompt "Choose a folder to share with DLNA clients")`
	cmd := exec.CommandContext(ctx, "osascript", "-e", script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if strings.Contains(strings.ToLower(msg), "cancel") || strings.Contains(strings.ToLower(msg), "-128") {
			return "", true, nil
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", false, errors.New("folder chooser failed: " + msg)
	}

	path := strings.TrimSpace(stdout.String())
	if path == "" {
		return "", true, nil
	}
	if path != "/" {
		path = strings.TrimRight(path, "/")
	}
	return path, false, nil
}

const indexHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>MacDLNA</title>
<style>
  :root {
    color-scheme: light dark;
    --bg: #f5f5f7; --card: #ffffff; --text: #1d1d1f; --muted: #6e6e73;
    --accent: #0071e3; --border: #d2d2d7; --danger: #d70015;
  }
  @media (prefers-color-scheme: dark) {
    :root { --bg: #000000; --card: #1c1c1e; --text: #f5f5f7; --muted: #98989d;
            --accent: #0a84ff; --border: #38383a; --danger: #ff453a; }
  }
  * { box-sizing: border-box; }
  body {
    margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
    background: var(--bg); color: var(--text); padding: 32px 20px;
    font: 15px/1.5 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Helvetica Neue", sans-serif;
  }
  main { width: 100%; max-width: 560px; }
  h1 { font-size: 34px; letter-spacing: -0.02em; margin: 0 0 4px; }
  .sub { color: var(--muted); margin: 0 0 24px; }
  .card { background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: 4px 18px; }
  .row { display: flex; gap: 16px; justify-content: space-between; padding: 12px 0; border-bottom: 1px solid var(--border); }
  .row:last-child { border-bottom: 0; }
  .label { color: var(--muted); flex: none; }
  .value { text-align: right; word-break: break-all; }
  .actions { display: flex; gap: 10px; margin: 20px 0 10px; }
  button {
    font: inherit; border-radius: 9px; padding: 10px 18px; cursor: pointer;
    border: 1px solid transparent; background: var(--accent); color: #fff;
  }
  button.secondary { background: transparent; color: var(--text); border-color: var(--border); }
  button:disabled { opacity: .45; cursor: default; }
  details { margin-top: 14px; color: var(--muted); }
  summary { cursor: pointer; }
  form { display: flex; gap: 8px; margin-top: 10px; }
  input {
    flex: 1; min-width: 0; font: inherit; padding: 9px 12px; border-radius: 9px;
    border: 1px solid var(--border); background: var(--bg); color: var(--text);
  }
  .msg { min-height: 22px; margin: 12px 0 0; font-size: 14px; color: var(--muted); }
  .msg.error { color: var(--danger); }
  .hint { color: var(--muted); font-size: 13px; margin-top: 22px; }
  .footer { text-align: center; margin-top: 24px; font-size: 12px; }
  .footer a { color: var(--muted); text-decoration: none; }
  .footer a:hover { color: var(--text); }
</style>
</head>
<body>
<main>
  <h1>MacDLNA</h1>
  <p class="sub">A tiny DLNA media server for your Mac.</p>

  <div class="card">
    <div class="row"><span class="label">Sharing</span><span class="value" id="folder">Loading&hellip;</span></div>
    <div class="row"><span class="label">Library</span><span class="value" id="stats">&mdash;</span></div>
    <div class="row"><span class="label">Visible as</span><span class="value" id="name">&mdash;</span></div>
    <div class="row"><span class="label">LAN address</span><span class="value" id="address">&mdash;</span></div>
  </div>

  <div class="actions">
    <button id="pick">Choose Folder&hellip;</button>
    <button id="refresh" class="secondary">Refresh</button>
  </div>

  <details>
    <summary>Type a folder path instead</summary>
    <form id="pathForm">
      <input id="pathInput" placeholder="/Users/you/Movies" autocomplete="off" spellcheck="false">
      <button type="submit">Share</button>
    </form>
  </details>

  <p id="msg" class="msg"></p>

  <p class="hint">On your TV, console, or player app, look for <b id="hintName">this server</b>
  under DLNA, UPnP, or &ldquo;Local Network&rdquo;. Keep this Mac awake and on the same network.</p>

  <p class="footer"><a href="#" id="quit">Quit server</a></p>
</main>
<script>
(function () {
  var busy = false;
  var appMode = false;
  function $(id) { return document.getElementById(id); }
  var msgEl = $('msg');

  function setMsg(text, isError) {
    msgEl.textContent = text || '';
    msgEl.className = isError ? 'msg error' : 'msg';
  }

  function plural(n, word) { return n + ' ' + word + (n === 1 ? '' : 's'); }

  function render(s) {
    if (!s || s.app !== 'MacDLNA') return;
    $('folder').textContent = s.folder || 'No folder selected';
    $('name').textContent = s.name;
    $('hintName').textContent = s.name;
    $('address').textContent = s.address;
    appMode = !!s.app_mode;
    $('quit').textContent = appMode ? 'Quit MacDLNA' : 'Quit server';
    if (s.folder) {
      $('stats').textContent = [
        plural(s.videos, 'video'), plural(s.audio, 'track'),
        plural(s.images, 'photo'), plural(s.folders, 'folder')
      ].join(' \u00b7 ');
    } else {
      $('stats').textContent = '\u2014';
    }
    if (s.error) {
      setMsg(s.error, true);
    } else if (!busy) {
      setMsg('');
    }
  }

  function setBusy(on, label) {
    busy = on;
    $('pick').disabled = on;
    $('refresh').disabled = on;
    if (on) setMsg(label || 'Working\u2026');
  }

  function post(url, body) {
    return fetch(url, {
      method: 'POST',
      headers: { 'X-MacDLNA': '1' },
      body: body || ''
    }).then(function (r) {
      return r.json().catch(function () {
        return { error: 'Unexpected response from the server' };
      });
    });
  }

  function run(fn) {
    if (busy) return;
    setBusy(true);
    fn().then(function (s) {
      if (!s) return;
      if (s.cancelled) { setMsg(''); return; }
      if (s.error) { setMsg(s.error, true); return; }
      render(s);
      setMsg('');
    }).catch(function (e) {
      setMsg(e.message || String(e), true);
    }).then(function () {
      setBusy(false);
    });
  }

  $('pick').addEventListener('click', function () {
    run(function () {
      setMsg('Waiting for the Finder dialog \u2014 it may open behind this window\u2026');
      return post('/api/pick');
    });
  });

  $('refresh').addEventListener('click', function () {
    run(function () {
      setMsg('Rescanning folder\u2026');
      return post('/api/refresh');
    });
  });

  $('pathForm').addEventListener('submit', function (e) {
    e.preventDefault();
    var path = $('pathInput').value.trim();
    if (!path) return;
    run(function () {
      setMsg('Scanning folder\u2026');
      return post('/api/folder', path);
    });
  });

  $('quit').addEventListener('click', function (e) {
    e.preventDefault();
    if (!confirm(appMode ? 'Quit MacDLNA and stop the DLNA server?' : 'Stop the DLNA server?')) return;
    post('/api/quit').then(function () {
      document.body.innerHTML = '<main><h1>Stopped</h1>' +
        '<p class="sub">The DLNA server has quit. You can close this tab.</p></main>';
    });
  });

  function poll() {
    fetch('/api/status').then(function (r) { return r.json(); })
      .then(render).catch(function () {});
  }
  poll();
  setInterval(poll, 3000);
})();
</script>
</body>
</html>
`
