// The size of the change made by the commits under a lease, read from git:
// the agent's own claim, with each count git cannot give left out.
import { execFile } from "node:child_process";

/** The size of the change a step made; a count left out is unknown. */
export interface Change {
  commits?: number;
  linesAdded?: number;
  linesRemoved?: number;
  files?: number;
}

function git(dir: string, ...args: string[]): Promise<string | null> {
  return new Promise((resolve) => {
    execFile("git", ["-C", dir, ...args], { timeout: 30_000, encoding: "utf8" },
      (err, stdout) => resolve(err ? null : stdout.trim()));
  });
}

/** The commit dir's working copy is on, or "" if it has none. */
export async function head(dir: string): Promise<string> {
  const h = await git(dir, "rev-parse", "--verify", "HEAD");
  return h && /^[0-9a-f]+$/.test(h) ? h : "";
}

function count(s: string | undefined): number | undefined {
  return s !== undefined && /^[0-9]+$/.test(s) ? Number(s) : undefined;
}

/** The commits made in dir since base, the lines they added and removed and
 * the files they touched, or null when nothing can be counted (no base, or
 * a history that no longer holds it). */
export async function changeSince(dir: string, base: string): Promise<Change | null> {
  if (!base || (await git(dir, "merge-base", "--is-ancestor", base, "HEAD")) === null) {
    return null;
  }
  const change: Change = {};
  const commits = count((await git(dir, "rev-list", "--count", `${base}..HEAD`)) ?? undefined);
  if (commits !== undefined) change.commits = commits;
  const stat = await git(dir, "diff", "--numstat", "--no-renames", base, "HEAD");
  if (stat === null) {
    return change;
  }
  let added = 0, removed = 0, files = 0, linesKnown = true;
  for (const line of stat.split("\n")) {
    const f = line.trim().split("\t");
    if (f.length < 3) continue;
    files++;
    const a = count(f[0]), r = count(f[1]);
    if (a === undefined || r === undefined) {
      linesKnown = false; // a binary file, given as "-"
      continue;
    }
    added += a;
    removed += r;
  }
  change.files = files;
  if (linesKnown) {
    change.linesAdded = added;
    change.linesRemoved = removed;
  }
  return change;
}
