package gateway

// Device tokens reach serve through this allowlist; anything not listed is
// refused. The host token (the TUI on the laptop) is not filtered. A device
// acts as the operator: the gateway calls serve with no caller.
var (
	// deviceReadMethods only read state. harness.list, harness.status,
	// harness.result and harness.image_status are here because the phone only
	// reads the harness: every other harness method starts, stops or judges a
	// run, reads its logs or database, or approves an image, and stays off the device
	// list. google.status and the Meet and Calendar reads are here; the Drive
	// and Gmail reads stay off the device list because they can expose any
	// document or mail, and google.client_set carries the client secret.
	deviceReadMethods = []string{
		"ping",
		"session.list", "session.get", "session.children", "session.read", "session.wait", "session.log",
		"session.transcript", "session.transcript_item", "session.process_output", "session.file",
		"pty.capture",
		"todo.get", "todo.summary",
		"notify.since",
		"usage.get",
		"ci.get",
		"agents.status", "agents.models",
		"overview.get", "overview.list",
		"repo.list", "host.stats", "host.version", "host.daemons", "resources.get",
		"resources.settings", "session.limits",
		"aws.status", "aws.login_status", "aws.log", "aws.setup_script", "aws.mint_spec",
		"harness.list", "harness.status", "harness.result", "harness.image_status",
		"feed.status", "feed.batches", "feed.events",
		"feed.search", "feed.event", "feed.insights", "feed.intel", "feed.sources",
		"local_models.list",
		"google.status", "google.meet_list", "google.meet_transcript", "google.calendar_list",
		"secret.list", "file.list", "file.get",
		"memory.recall", "memory.pages", "memory.status",
		"context.stats",
	}
	// deviceWriteMethods change state but cannot publish outside the host.
	// todo.mirror is left out: it stands for the agent's own task list, which
	// a phone does not have. session.terminate stops an agent, but any paired
	// phone may call it: the app confirms, and it refuses work it would lose
	// without an explicit discard. todo.update and todo.remove on a gate item
	// also need allow_destructive (gate_todo.go). feed.source_set is here for
	// pausing; any other field needs allow_destructive (gate_feed_sources.go).
	// context.put and context.vote carry source device (gate_context.go), and a
	// host note from context.put needs allow_destructive.
	// todo.approve_design and
	// todo.approve_review stay here because serve accepts them only from the
	// list's own session, and a device has no caller.
	deviceWriteMethods = []string{
		"session.prompt", "session.rename", "session.move", "session.pin",
		"session.terminate",
		"steer.send",
		"todo.add", "todo.update", "todo.move", "todo.remove",
		"todo.ensure_done", "todo.mark_met", "todo.gate",
		"todo.approve_design", "todo.approve_review",
		"ci.watch",
		"file.delete",
		"feed.source_set",
		"push.register", "push.unregister",
		"context.put", "context.vote",
	}
	// deviceDestructiveMethods kill terminals, drop sessions, post to GitHub,
	// replace agent installs, or amount to a shell on the host: raw terminal
	// input and starting an agent or a command. A device needs allow_destructive,
	// as it does for the terminal WebSocket. session.prompt and steer.send are
	// not here: they reach the agent's composer or its open dialog, not a shell.
	// aws.login_start is here because approval is often one tap in a browser
	// that already holds the portal session, so it can mint a host credential.
	// aws.login_code and aws.logout are here because one submits a console
	// sign-in code and the other ends a profile's console session.
	// aws.credentials_put is here because it replaces a profile's host
	// credentials. google.auth_start and google.logout are here because they
	// replace or remove the host's Google login. The feed.source_* writes are
	// here because they change what the host reads from other systems and
	// delete stored events.
	// session.revive is here because it relaunches an agent process on the
	// host, as session.restart does.
	// host.update, host.restart and gateway.restart_serve are here because they
	// restart daemons. resources.settings_set is here because it changes every
	// running session's memory limits; session.limits is a read method whose
	// writes (a size, clear or force) need allow_destructive (gate_limits.go). host.logs is here because pty.run could read the same
	// journal; its redaction protects the screen, not this boundary.
	// memory.forget is here because it deletes a shared memory for every
	// session. memory.retain, memory.retain_turns and memory.reflect are on no
	// device list: a phone does not write memories, and reflect spends tokens.
	// context.forget, context.promote and context.pin change which notes every
	// session gets. The other context reads stay off the device list.
	deviceDestructiveMethods = []string{
		"pty.input", "pty.create", "pty.run", "pty.kill", "pty.forget",
		"session.create", "session.restart", "session.revive", "session.forget",
		"review.post",
		"agents.update", "agents.install", "agents.move_prefix",
		"aws.login_start", "aws.login_code", "aws.logout", "aws.credentials_put",
		"overview.run",
		"host.update", "host.restart", "host.logs",
		"resources.settings_set",
		"gateway.restart_serve",
		"secret.set", "secret.delete",
		"local_models.detect", "local_models.add", "local_models.set", "local_models.remove",
		"google.auth_start", "google.logout",
		"feed.source_add", "feed.source_remove", "feed.source_test", "feed.source_backfill",
		"feed.source_purge", "feed.source_dryrun",
		"memory.forget",
		"context.forget", "context.promote", "context.pin",
	}
	// gatewayMethods are answered by the gateway itself, not serve.
	gatewayMethods = []string{"push.register", "push.unregister", "gateway.restart_serve"}
)

var (
	deviceAllowed     = toSet(deviceReadMethods, deviceWriteMethods)
	deviceDestructive = toSet(deviceDestructiveMethods)
)

// deviceMayCall reports whether a device token may call method.
func deviceMayCall(method string, allowDestructive bool) bool {
	if deviceAllowed[method] {
		return true
	}
	return allowDestructive && deviceDestructive[method]
}

func toSet(lists ...[]string) map[string]bool {
	out := map[string]bool{}
	for _, l := range lists {
		for _, m := range l {
			out[m] = true
		}
	}
	return out
}
