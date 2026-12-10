package agenthook

// steerPluginCore is the JavaScript both the Pi extension and the OpenCode
// plugin share to deliver queued steering notes without typing. It expects
// spawn, fs, os and path to be imported by the including source.
//
// startSteer watches ~/.aiman/steer/pending for this session's flag (serve
// keeps the file while a note is claimable), claims in a child process
// ("aiman steer claim --hook text"), hands the text to deliver, and acks only
// after deliver returned; a failed deliver sends no ack, so the lease expires
// and the note returns to the queue. One claim runs at a time; an event during
// a claim runs one more pass after it. It never blocks the agent's event
// thread and does nothing outside an aiman session.
const steerPluginCore = `
function startSteer(deliver) {
  const id = process.env.AIMAN_ID;
  if (process.env.AIMAN_ENV !== "1" || !id) {
    return () => {};
  }
  const bin = process.env.AIMAN_BIN_PATH || "aiman";
  const dir = path.join(process.env.HOME || os.homedir(), ".aiman", "steer", "pending");
  let running = false;
  let again = false;
  let stopped = false;
  let watcher = null;

  const exec = (args) =>
    new Promise((resolve) => {
      let out = "";
      try {
        const child = spawn(bin, args, { stdio: ["ignore", "pipe", "ignore"] });
        child.stdout?.on("data", (d) => {
          out += d;
        });
        // Unhandled, a spawn error (aiman missing) would take the agent down.
        child.on("error", () => resolve(""));
        child.on("close", () => resolve(out));
      } catch {
        resolve("");
      }
    });

  const claimOnce = async () => {
    let claim;
    try {
      claim = JSON.parse((await exec(["steer", "claim", "--hook", "text"])).trim());
    } catch {
      return;
    }
    if (!claim || typeof claim.text !== "string" || !claim.text || !claim.lease) {
      return;
    }
    try {
      await deliver(claim.text);
    } catch {
      return;
    }
    await exec(["steer", "ack", String(claim.lease)]);
  };

  const pass = async () => {
    if (running) {
      again = true;
      return;
    }
    running = true;
    try {
      do {
        again = false;
        await claimOnce();
      } while (again && !stopped);
    } finally {
      running = false;
    }
  };

  try {
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    watcher = fs.watch(dir, (_kind, name) => {
      if (!stopped && (!name || String(name) === id)) {
        void pass();
      }
    });
    watcher.on("error", () => {});
    if (fs.existsSync(path.join(dir, id))) {
      void pass();
    }
  } catch {
    // Without a watch the note is typed by serve instead.
  }
  return () => {
    stopped = true;
    try {
      watcher?.close();
    } catch {
      // Already closed.
    }
  };
}
`
