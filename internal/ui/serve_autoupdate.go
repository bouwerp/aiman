package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
)

// autoUpdateRetryAfter is how long to wait before trying a remote again after an
// update attempt. An update that failed will most likely fail the same way a
// minute later, and a probe arrives every few seconds.
const autoUpdateRetryAfter = 30 * time.Minute

// maybeAutoUpdateServe updates a remote's serve when it is running an older
// release than this client.
//
// Nearly every fix to the runtime lives in serve and the holder rather than in
// the TUI, so a remote left behind quietly loses them: previews render from an
// old renderer, prompts are delivered by an old code path, activity is never
// published. Noticing that is not something a user should have to do by hand
// when the client already knows both version numbers.
//
// Deliberately narrow:
//
//   - serve only. The trigger daemon runs autonomous work on a schedule, and
//     restarting it unasked could interrupt a run.
//   - running only. A stopped or missing serve is an install decision, not an
//     update.
//   - strictly older only, and only when both sides report a real release. See
//     remotesvc.Outdated for why a dev build or a newer remote is left alone.
//   - not while the host's own install (the probe's SELFUPDATE= line) is
//     started and younger than remotesvc.OpTimeout.
//   - not the gateway of a host whose own update manager runs (the serve
//     probe's HostManaged); the host updates it. The Daemons tab's manual u
//     still does.
//   - once per remote per interval, so a repeatedly failing update does not
//     retry on every probe.
func (m *Model) maybeAutoUpdateServe(d domain.Daemon) tea.Cmd {
	if !m.cfg.AutoUpdateRemotes() {
		return nil
	}
	switch d.Kind {
	case string(remotesvc.KindServe), string(remotesvc.KindGateway):
	default:
		return nil
	}
	if d.Status != domain.DaemonStatusRunning {
		return nil
	}
	// The host's own install carries serve and the gateway; a second install
	// from here would pkill the first.
	if hostSelfUpdating(d.SelfUpdate) || hostSelfUpdating(m.daemons[domain.DaemonKey(d.RemoteHost, string(remotesvc.KindServe))].SelfUpdate) {
		return nil
	}
	if d.Kind == string(remotesvc.KindGateway) && m.daemons[domain.DaemonKey(d.RemoteHost, string(remotesvc.KindServe))].HostManaged {
		return nil
	}
	remote, local, outdated := remotesvc.Outdated(d.Version, m.version)
	if !outdated {
		return nil
	}
	if m.serveUpdateAt == nil {
		m.serveUpdateAt = map[string]time.Time{}
	}
	// A serve update in flight already carries the gateway with it.
	if d.Kind == string(remotesvc.KindGateway) {
		last, tried := m.serveUpdateAt[d.RemoteHost+"\x00"+string(remotesvc.KindServe)]
		if tried && time.Since(last) < remotesvc.OpTimeout {
			return nil
		}
	}
	key := d.RemoteHost + "\x00" + d.Kind
	if last, tried := m.serveUpdateAt[key]; tried && time.Since(last) < autoUpdateRetryAfter {
		return nil
	}
	m.serveUpdateAt[key] = time.Now()

	kind := remotesvc.Kind(d.Kind)
	m.logPersistent("auto-updating %s on %s: %s -> %s", kind, d.RemoteHost, remote, local)
	label := daemonKindLabel(d.Kind)
	return tea.Batch(
		m.showToast("updating "+label+" on "+d.RemoteHost+" ("+remote.String()+" → "+local.String()+")", false, 8*time.Second),
		remoteServiceOpCmd(m.cfg, d.RemoteHost, m.serveConfigOptions(d.RemoteHost), kind, "update", local.String(), true),
	)
}
