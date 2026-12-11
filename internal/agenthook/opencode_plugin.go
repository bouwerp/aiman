package agenthook

// OpenCodePluginSource is the OpenCode 2 server plugin at
// ~/.aiman/opencode/aiman/server.ts. OpenCode loads it only from the launcher's
// OPENCODE_CONFIG_CONTENT. It is plain JavaScript (valid TypeScript) with no
// imports beyond node:child_process, so OpenCode and node load it as it is.
//
// setup subscribes to the event stream and reports lifecycle state to serve
// with vendor "opencode", so serve can tell its sidecar from another agent's.
// The function setup returns is OpenCode's cleanup: it reports the last
// session ended.
const OpenCodePluginSource = `import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

// Serve ignores a report whose seq is below the last one it applied. A counter
// would restart at 1 in every new process, so seq is time-based.
let lastSeq = 0;
function nextSeq() {
  lastSeq = Math.max(lastSeq + 1, Date.now());
  return lastSeq;
}

// Reports run one child at a time, so serve gets them in seq order and a
// burst of events never starts a burst of processes.
let queue = Promise.resolve();

function send(body) {
  return new Promise((resolve) => {
    try {
      const bin = process.env.AIMAN_BIN_PATH || "aiman";
      const child = spawn(bin, ["session", "report-agent-session", "--from-stdin"], {
        stdio: ["pipe", "ignore", "ignore"],
      });
      // Unhandled, a spawn error (aiman missing) would take OpenCode down.
      child.on("error", () => resolve());
      child.on("close", () => resolve());
      child.stdin?.on("error", () => {});
      child.stdin?.end(body);
    } catch {
      // Reporting must never break the agent.
      resolve();
    }
  });
}

function report(payload) {
  if (process.env.AIMAN_ENV !== "1" || !process.env.AIMAN_ID) {
    return;
  }
  const body = JSON.stringify({ source: "lifecycle", vendor: "opencode", seq: nextSeq(), ...payload });
  queue = queue.then(() => send(body));
}

function dataOf(event) {
  return event?.data || event?.properties || {};
}

function sessionOf(event) {
  const d = dataOf(event);
  return d.sessionID || d.session_id || d.info?.sessionID || d.info?.id || d.session?.id || "";
}

// titleOf reads a session title only from session events: a permission
// event's title names the permission.
function titleOf(event) {
  if (event?.type !== "session.created" && event?.type !== "session.updated") {
    return "";
  }
  const d = dataOf(event);
  return d.title || d.info?.title || d.session?.title || "";
}

// permissionTitle names what the agent asks for. OpenCode 2.4 sends message
// and action on permission.asked; title is kept for the contract's shape.
function permissionTitle(event) {
  const d = dataOf(event);
  return d.title || d.message || d.action || "";
}

// stateOf maps one event to the report it sends, or null for none.
function stateOf(event) {
  switch (event?.type) {
    case "session.execution.started":
      return { state: "working" };
    case "session.execution.succeeded":
    case "session.execution.failed":
    case "session.execution.interrupted":
      return { state: "idle" };
    case "permission.asked": {
      const message = permissionTitle(event);
      return typeof message === "string" && message ? { state: "waiting_input", message } : { state: "waiting_input" };
    }
    case "permission.replied":
      return { state: "working" };
    case "session.deleted":
      return { ended: true };
    default:
      return null;
  }
}

export default {
  id: "aiman",
  // OpenCode 2.4 calls setup(ctx) with the options on ctx.options; a second
  // argument wins when given.
  setup(ctx, options) {
    const opts = options ?? ctx?.options ?? {};
    const seen = new Set();
    let last = "";
    const abort = new AbortController();
    // Queued notes enter OpenCode's steer queue for the session seen last.
    // The launcher config sets steer: false until the live mid-turn check passes.
    const stopSteer =
      opts.steer === false
        ? () => {}
        : startSteer(async (text) => {
            if (!last) {
              throw new Error("no session yet");
            }
            await ctx.session.prompt({ sessionID: last, text, delivery: "steer" });
          });

    // Notes, on while ~/.aiman/hooks/memory-hook.sh exists. The pack
    // waits in the session's inbox for its next run (resume: false), so it
    // starts no reply of its own.
    const memoryOff = opts.memory === false;
    const reminder = memoryReminder(async (text) => {
      if (!last) {
        throw new Error("no session yet");
      }
      await ctx.session.prompt({ sessionID: last, text, delivery: "queue", resume: false });
    });

    const handle = (event) => {
      const session_id = sessionOf(event);
      if (!session_id) {
        return;
      }
      last = session_id;
      const out = stateOf(event);
      const title = titleOf(event);
      const identity = title ? { session_id, title } : { session_id };
      if (!seen.has(session_id)) {
        seen.add(session_id);
        if (!memoryOff) {
          void memoryRecall(async (text) => {
            await ctx.session.prompt({ sessionID: session_id, text, delivery: "queue", resume: false });
          });
        }
        // session.created, or the first event of a resumed session, names the
        // conversation; a state event carries the id itself.
        if (!out) {
          report(identity);
          return;
        }
      }
      if (out) {
        report({ ...identity, ...out });
      }
      if (!memoryOff) {
        if (event?.type === "session.execution.started") {
          reminder.turn();
        } else if (String(event?.type ?? "").includes("tool")) {
          reminder.tool(event);
        }
      }
    };

    (async () => {
      try {
        const stream = ctx?.event?.subscribe?.({ signal: abort.signal });
        if (!stream) {
          return;
        }
        for await (const event of stream) {
          try {
            handle(event);
          } catch {
            // One bad event must not end the stream.
          }
        }
      } catch {
        // A closed stream ends reporting, not the agent.
      }
    })();

    // Lean prompt for local models: one context hook per listed provider, so
    // OpenCode scopes it and a cloud model's request is never changed.
    const keep = new Set(["aiman", "aiman-harness"]);
    // Code Mode's section tells the model to call execute, which lean removes,
    // so the section goes with it: from "# Code Mode" to the next top-level
    // heading, the skills list or the environment block.
    const codeMode = /^# Code Mode\n[\s\S]*?(?=^# |^<available_skills>|^<env>|(?![\s\S]))/m;
    const slim = (text) =>
      text.replace(codeMode, "").replace(/<available_skills>[\s\S]*?<\/available_skills>/g, (block) =>
        block.replace(/[ \t]*<skill>[\s\S]*?<\/skill>\n?/g, (skill) => {
          const name = /<name>\s*([^<]*?)\s*<\/name>/.exec(skill);
          return name && keep.has(name[1]) ? skill : "";
        }),
      );
    const lean = (event) => {
      if (event?.tools) {
        delete event.tools.execute;
        delete event.tools.websearch;
        delete event.tools.webfetch;
      }
      for (const part of event?.system ?? []) {
        if (part?.type === "text" && typeof part.text === "string") {
          part.text = slim(part.text);
        }
      }
    };
    const disposers = [];
    const ids = Array.isArray(opts.lean) ? opts.lean.filter((id) => typeof id === "string" && id) : [];
    for (const providerID of ids) {
      Promise.resolve(ctx?.session?.hook?.("context", lean, { providerID }))
        .then((d) => d && disposers.push(d))
        .catch(() => {});
    }

    return () => {
      if (last) {
        report({ session_id: last, ended: true });
      }
      stopSteer();
      abort.abort();
      for (const d of disposers) {
        Promise.resolve(d.dispose?.()).catch(() => {});
      }
    };
  },
};
` + steerPluginCore + memoryPluginCore
