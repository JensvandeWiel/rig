// OpenCode guard: refuses changes to protected files and ways round the git
// hooks, and sends the agent back to work while `make check` fails. The edit
// and shell deny rules in opencode.json back this up.
import { execFile } from "node:child_process";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const run = promisify(execFile);
const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..");

// Follow-ups in a row before the plugin gives up and leaves it to the user.
const maxRetries = 3;

// Throws, which refuses the tool call, unless scripts/guard allows it. A guard
// that cannot run refuses too.
async function guard(kind, value) {
  try {
    await run(resolve(root, "scripts/guard"), [kind, value]);
  } catch (error) {
    throw new Error(error.stdout?.trim() || `Blocked by the rig guard: ${error.message}`);
  }
}

// The files a patch touches, from its "*** Update File: path" style headers.
function patchedFiles(patch) {
  return [...patch.matchAll(/^\*\*\* (?:(?:Add|Update|Delete) File|Move to): (.+)$/gm)].map((m) => m[1].trim());
}

async function before({ tool, input }) {
  if (tool === "read" || tool === "glob" || tool === "grep") return;
  if (typeof input?.command === "string") {
    await guard("command", input.command);
    // A command run inside a protected directory can name files without a path.
    if (input.workdir) await guard("path", input.workdir);
  }
  const files = [input?.path, input?.filePath, ...patchedFiles(input?.patchText ?? "")];
  for (const file of files) {
    if (typeof file === "string" && file) await guard("path", file);
  }
}

export default {
  id: "rig-guard",
  async setup(ctx) {
    // Sessions that used a tool here since their last clean finish.
    const worked = new Map();
    const checking = new Set();

    await ctx.tool.hook("execute.before", async (event) => {
      await before(event);
      if (!worked.has(event.sessionID)) worked.set(event.sessionID, 0);
    });

    async function finished(sessionID) {
      if (!worked.has(sessionID) || checking.has(sessionID)) return;
      checking.add(sessionID);
      try {
        await run(resolve(root, "scripts/check-done"), { maxBuffer: 16 * 1024 * 1024 });
        worked.delete(sessionID);
      } catch (error) {
        const retries = worked.get(sessionID);
        if (retries >= maxRetries) {
          console.warn("[rig-guard] make check still fails, giving up");
          worked.delete(sessionID);
          return;
        }
        worked.set(sessionID, retries + 1);
        await ctx.session.prompt({ sessionID, text: error.stdout || error.message });
      } finally {
        checking.delete(sessionID);
      }
    }

    const controller = new AbortController();
    (async () => {
      for await (const event of ctx.event.subscribe({ signal: controller.signal })) {
        if (event.type === "session.execution.succeeded") await finished(event.data.sessionID);
      }
    })().catch((error) => {
      if (!controller.signal.aborted) console.warn("[rig-guard] event stream failed:", error.message);
    });
    return () => controller.abort();
  },
};
