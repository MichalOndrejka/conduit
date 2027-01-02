// Run with: node --test .claude/hooks/git-guard.test.mjs
import assert from "node:assert/strict";
import test from "node:test";
import { check } from "./git-guard.mjs";

const on = (branch) => (line) => check(line, process.cwd(), () => branch);

test("blocks what AGENTS.md forbids", () => {
  const cases = [
    ["main", "git commit -m 'x'"],
    ["main", "git add . && git commit -m x"],
    ["main", "git -c user.name=a commit -m x"],
    ["main", "git push"],
    ["main", "git push --tags"],
    ["main", "git push -u origin HEAD"],
    ["fix/a", "git push origin main"],
    ["fix/a", "git push origin HEAD:main"],
    ["fix/a", "git push origin fix/a:refs/heads/main"],
    ["fix/a", "git push origin --delete main"],
    ["fix/a", "git push --all origin"],
    ["fix/a", "git push --force"],
    ["fix/a", "git push -uf origin fix/a"],
    ["fix/a", "git push --force-with-lease origin fix/a"],
    ["fix/a", "git push origin +fix/a"],
    ["fix/a", "git switch main; git commit -m x"],
    ["fix/a", "gh pr merge 12 --squash"],
    ["fix/a", "npm test\ngh pr merge 12"],
    ["main", "git commit -m \"$(cat <<'EOF'\nmessage\nEOF\n)\""],
    ["fix/a", "git commit -F - <<'EOF'\nmessage\nEOF\ngit push origin main"],
  ];
  for (const [branch, line] of cases) assert.notEqual(on(branch)(line), "", line);
});

test("allows the normal workflow", () => {
  const cases = [
    ["fix/a", "git commit -m 'x'"],
    ["fix/a", "git push -u origin fix/a"],
    ["fix/a", "git push"],
    ["fix/main", "git push origin fix/main"],
    ["main", "git switch -c fix/a && git add . && git commit -m x"],
    ["main", "git pull --ff-only"],
    ["main", "git push origin v1.2.3"],
    ["main", "git log --grep commit"],
    ["main", "echo 'git push --force'"],
    ["fix/a", "gh pr create --base main"],
    ["fix/a", "git commit -m 'Explain why; git push --force is blocked'"],
    ["fix/a", "git commit -m \"$(cat <<'EOF'\nBlock it\n\ngit push --force\nEOF\n)\""],
    ["fix/a", "git commit -m @'\nBlock it\n\ngit push origin main\n'@"],
  ];
  for (const [branch, line] of cases) assert.equal(on(branch)(line), "", line);
});

test("uses the branch of the directory the command runs in", () => {
  const branchOf = (dir) => (/other$/.test(dir) ? "main" : "fix/a");
  assert.notEqual(check("git -C ../other commit -m x", process.cwd(), branchOf), "");
  assert.notEqual(check("cd ../other && git commit -m x", process.cwd(), branchOf), "");
  assert.equal(check("git commit -m x", process.cwd(), branchOf), "");
});
