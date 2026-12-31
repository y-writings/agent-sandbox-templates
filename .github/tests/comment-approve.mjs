// Run from the repository root with Node.js:
// dir=$(mktemp -d)
// npm install --prefix "$dir" --ignore-scripts @actions/expressions@0.3.62 yaml@2.9.1
// cp .github/tests/comment-approve.mjs "$dir" && node "$dir/comment-approve.mjs"
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Evaluator, Lexer, Parser, data } from "@actions/expressions";
import { parse } from "yaml";

const workflow = parse(readFileSync(".github/workflows/00-comment-approve.yaml", "utf8"));
const tokens = new Lexer(`!!(${workflow.jobs.approve.if})`).lex().tokens;
const condition = new Parser(tokens, ["github"], []).parse();

function check(name, change, expected = false, jobEligible = expected) {
  const github = {
    event_name: "issue_comment",
    event: {
      repository: { owner: { id: 96107941 } },
      action: "created",
      issue: { state: "open", pull_request: { number: 1 } },
      comment: { body: "approve", user: { id: 96107941, type: "User", login: "renamed-owner" } },
    },
  };
  change(github);
  const context = JSON.parse(JSON.stringify({ github }), data.reviver);
  const result = new Evaluator(condition, context).evaluate();
  const dir = mkdtempSync(join(tmpdir(), "approval-"));
  try {
    const event = join(dir, "event.json");
    const output = join(dir, "output");
    writeFileSync(event, JSON.stringify(github.event));
    execFileSync("bash", ["-e", "-c", workflow.jobs.approve.steps[0].run], {
      env: { PATH: process.env.PATH, GITHUB_EVENT_NAME: github.event_name,
        GITHUB_EVENT_PATH: event, GITHUB_OUTPUT: output },
    });
    assert.equal(readFileSync(output, "utf8").trim(), expected ? "matched=true" : "", name);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
  assert.equal(result.coerceString(), String(jobEligible), name);
}

check("renamed owner", () => {}, true);
check("reclaimed login", ({ event }) => {
  event.comment.user = { id: 123, type: "User", login: "y-writings" };
});
check("missing ID", ({ event }) => delete event.comment.user.id);
check("other event", (github) => { github.event_name = "pull_request_target"; });
check("edited comment", ({ event }) => { event.action = "edited"; });
check("ordinary issue", ({ event }) => delete event.issue.pull_request);
check("closed PR", ({ event }) => { event.issue.state = "closed"; });
check("different command", ({ event }) => { event.comment.body = "approve now"; });
check("bot", ({ event }) => { event.comment.user.type = "Bot"; });
check("different owner", ({ event }) => { event.repository.owner.id = 123; });
check("PR event", (github) => { github.event_name = "pull_request"; });
// Actions coerces these values. The exact check must reject them before token creation.
check("uppercase", ({ event }) => { event.comment.body = "APPROVE"; }, false, true);
check("string ID", ({ event }) => { event.comment.user.id = "96107941"; }, false, true);
for (const step of workflow.jobs.approve.steps.slice(1)) {
  assert.equal(step.if, "steps.check.outputs.matched == 'true'");
}

const entire = parse(readFileSync(".github/workflows/00-entire-checkpoint-collection.yaml", "utf8"));
const docs = workflow.jobs["approve-docs-and-config"];
for (const job of [docs, entire.jobs["update-pr-body"]]) {
  const guard = new Parser(new Lexer(job.if).lex().tokens, ["github", "vars"], []).parse();
  for (const [head, expected] of [["owner/repo", true], ["fork/repo", false], [null, false]]) {
    const github = {
      repository: "owner/repo",
      event_name: "pull_request",
      event: { pull_request: { head: { repo: head && { full_name: head } } } },
    };
    for (const appId of ["123", "", undefined]) {
      const vars = { PR_APPROVER_APP_ID: appId };
      const context = JSON.parse(JSON.stringify({ github, vars }), data.reviver);
      const eligible = expected && (job !== docs || Boolean(appId));
      assert.equal(new Evaluator(guard, context).evaluate().coerceString(), String(eligible));
    }
  }
}
