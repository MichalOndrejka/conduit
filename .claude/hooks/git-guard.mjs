// PreToolUse hook: blocks the git commands AGENTS.md forbids (commits on
// main, pushes to main, force-pushes, gh pr merge) before they run. It catches
// mistakes, not evasion: the GitHub ruleset on main is the real protection.
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

// parse splits a command line into simple commands, each a list of words.
// Quoted text stays one word, and heredoc and here-string bodies are dropped,
// so a commit message that mentions "git push --force" isn't read as one.
export function parse(line) {
  line = line
    .replace(/@(['"])\r?\n[\s\S]*?\r?\n\1@/g, "TEXT")
    .replace(/<<-?\s*(['"]?)(\w+)\1([^\n]*)\n[\s\S]*?\n\s*\2(?=\s|\)|$)/g, "$3");
  const commands = [[]];
  let word = null;
  let quote = "";
  const endWord = () => {
    if (word !== null) commands.at(-1).push(word);
    word = null;
  };
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote) {
      if (c === quote) quote = "";
      else if (quote === '"' && (c === "\\" || c === "`") && line[i + 1] === '"') word += line[++i];
      else word += c;
    } else if (c === '"' || c === "'") {
      quote = c;
      word ??= "";
    } else if (";&|\n(){}".includes(c)) {
      endWord();
      commands.push([]);
    } else if (/\s/.test(c)) {
      endWord();
    } else {
      word = (word ?? "") + c;
    }
  }
  endWord();
  return commands.filter((words) => words.length);
}

const isMain = (ref) => /^(refs\/heads\/)?main$/.test(ref);

function checkPush(args, branch) {
  if (args.some((a) => /^--(force|mirror)/.test(a) || /^-[a-z]*f/.test(a))) {
    return "Force-pushing is not allowed in this repository. Add a new commit instead.";
  }
  const [, ...refs] = args.filter((a) => !a.startsWith("-"));
  if (refs.some((r) => r.startsWith("+"))) {
    return "A + refspec is a force-push, which is not allowed in this repository.";
  }
  const targets = refs.map((r) => r.split(":").pop()).map((r) => (/^(HEAD|@)$/.test(r) ? branch() : r));
  if (!refs.length) targets.push(branch());
  if (args.some((a) => /^--(all|branches)$/.test(a)) || targets.some(isMain)) {
    return "main only accepts pull requests. Push a branch and open a PR.";
  }
  return "";
}

// check returns why the command line must not run, or "". branchOf(dir) is
// the branch checked out in dir.
export function check(line, cwd, branchOf) {
  let dir = cwd;
  let switched = ""; // the branch an earlier command on this line switched to
  for (const words of parse(line)) {
    while (words.length && (/^\w+=/.test(words[0]) || /^(env|command|sudo|then|do|else|if|!)$/.test(words[0]))) {
      words.shift();
    }
    const name = (words.shift() ?? "").replace(/^.*[\\/]/, "").replace(/\.exe$/i, "");
    if (/^(cd|pushd|Set-Location)$/i.test(name)) {
      const to = words.find((w) => !w.startsWith("-"));
      if (to) {
        dir = resolve(dir, process.platform === "win32" ? to.replace(/^\/([a-z])(?=\/|$)/i, "$1:/") : to);
        switched = "";
      }
      continue;
    }
    if (name === "gh" && words[0] === "pr" && words[1] === "merge") {
      return "The user merges pull requests. Leave this one open.";
    }
    if (name !== "git") continue;

    let gitDir = dir;
    while (words[0]?.startsWith("-")) {
      const option = words.shift();
      if (option === "-C") gitDir = resolve(dir, words.shift() ?? "");
      else if (option === "-c") words.shift();
    }
    const sub = words.shift();
    const branch = () => (gitDir === dir && switched) || branchOf(gitDir);
    if (sub === "switch" || sub === "checkout") {
      if (!words.includes("--")) switched = words.find((w) => !w.startsWith("-")) ?? switched;
    } else if (sub === "commit" && isMain(branch())) {
      return "main only accepts pull requests. Create a branch first: git switch -c <type>/<short-name>";
    } else if (sub === "push") {
      const reason = checkPush(words, branch);
      if (reason) return reason;
    }
  }
  return "";
}

function currentBranch(dir) {
  const run = spawnSync("git", ["-C", dir, "branch", "--show-current"], { encoding: "utf8" });
  return (run.stdout ?? "").trim();
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const input = JSON.parse(readFileSync(0, "utf8"));
  const reason = check(input.tool_input?.command ?? "", input.cwd ?? process.cwd(), currentBranch);
  if (reason) {
    console.error(`Blocked by .claude/hooks/git-guard.mjs: ${reason}`);
    process.exit(2);
  }
}
