// Run from the repository root with Node.js:
// dir=$(mktemp -d)
// npm install --prefix "$dir" --ignore-scripts @actions/expressions@0.3.62 yaml@2.9.1
// cp .github/tests/comment-approve.mjs "$dir" && node "$dir/comment-approve.mjs"
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Evaluator, Lexer, Parser, data } from "@actions/expressions";
import { parse } from "yaml";

const workflow = parse(readFileSync(".github/workflows/00-comment-approve.yaml", "utf8"));
const tokens = new Lexer(`!!(${workflow.jobs.approve.if})`).lex().tokens;
const condition = new Parser(tokens, ["github"], []).parse();

function check(name, change, expected = false) {
  const github = {
    event_name: "issue_comment",
    event: {
      action: "created",
      issue: { state: "open", pull_request: { number: 1 } },
      comment: { body: "approve", user: { id: 96107941, login: "renamed-owner" } },
    },
  };
  change(github);
  const context = JSON.parse(JSON.stringify({ github }), data.reviver);
  const result = new Evaluator(condition, context).evaluate();
  assert.equal(result.coerceString(), String(expected), name);
}

check("renamed owner", () => {}, true);
check("reclaimed login", ({ event }) => {
  event.comment.user = { id: 123, login: "y-writings" };
});
check("missing ID", ({ event }) => delete event.comment.user.id);
check("other event", (github) => { github.event_name = "pull_request_target"; });
check("edited comment", ({ event }) => { event.action = "edited"; });
check("ordinary issue", ({ event }) => delete event.issue.pull_request);
check("closed PR", ({ event }) => { event.issue.state = "closed"; });
check("different command", ({ event }) => { event.comment.body = "approve now"; });
