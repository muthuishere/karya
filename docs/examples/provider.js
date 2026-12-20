#!/usr/bin/env node
// Karya exec provider skeleton (docs/exec-provider.md). Replace answer().
const readline = require("readline");
const rl = readline.createInterface({ input: process.stdin });
const send = (ev) => process.stdout.write(JSON.stringify(ev) + "\n");
const waiting = new Map(); // ask id -> resolve

let turn = null;
rl.on("line", (line) => {
  let msg;
  try { msg = JSON.parse(line); } catch { return; }
  if (msg.type === "turn" && !turn) { turn = msg; run(msg).catch((e) => { send({ type: "error", error: String(e) }); process.exit(1); }); }
  if (msg.type === "answer" && waiting.has(msg.id)) { waiting.get(msg.id)(msg); waiting.delete(msg.id); }
});

function ask(id, question, options = ["yes", "no"]) {
  return new Promise((resolve) => { waiting.set(id, resolve); send({ type: "ask", id, question, options }); });
}

async function run(t) {
  // Before anything that changes files or runs commands, ask in default mode:
  //   if (t.mode === "default") { const a = await ask("q1", "Run `npm test`?"); if (!a.ok || a.answer !== "yes") ... }
  for await (const chunk of answer(t)) send({ type: "text", text: chunk });
  send({ type: "state", state: t.state || "" }); // e.g. your backend's session id
  send({ type: "done" });
  process.exit(0);
}

// answer streams the reply. t.prompt is the new message, t.history the earlier
// turns, t.model the part after "provider/". Call your model or tool here.
async function* answer(t) {
  yield `(${t.model}) you said: ${t.prompt}`;
}
