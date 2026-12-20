import { useState } from 'react';

type Harness = {
  id: 'standard' | 'freehand' | 'codemode';
  label: string;
  tag: string;
  pitch: string;
  sees: string[];
  points: string[];
  needs: string;
  pick: string;
  demo: string;
};

const HARNESSES: Harness[] = [
  {
    id: 'standard',
    label: 'standard',
    tag: 'the default',
    pitch: 'Karya\'s full tool loop: tiered tool loading, prompt caching, skills, MCP servers and sub-agents.',
    sees: ['bash', 'read', 'edit', 'write', 'grep', 'glob', 'skill', 'skill_search', 'tool_search', 'task', 'MCP tools'],
    points: [
      'Core tools (bash, read, edit, write, grep, glob, skill, skill_search) are always sent in full; the rest load in tiers, the most used kept loaded and others found with tool_search, within KARYA_TOOL_BUDGET.',
      'Sub-agents (task) start clean and read the parent session on demand with session_context.',
      'Skills, memory, web, LSP, threads and Plan Mode are all available.',
    ],
    needs: 'Nothing extra.',
    pick: 'Day-to-day work, any model, long sessions that need sub-agents and MCP.',
    demo: '/harness standard',
  },
  {
    id: 'freehand',
    label: 'freehand',
    tag: 'bash for everything',
    pitch: 'A short prompt and one tool. The model does everything through the shell, reaches every other tool with tn-tool, and edits its own context.',
    sees: ['bash', 'every other tool, Karya\'s and MCP, through tn-tool'],
    points: [
      'tn-tool list, help and call reach Karya\'s other tools and connected MCP tools from bash; no MCP schema is sent.',
      'Its context is transcript.json, which it can edit with bash; a [harness] note after every turn reports context, tokens, cost and time.',
      'Skills and memories are not loaded; the prompt says where they are on disk.',
      'Permissions, hooks and overflow compaction still apply. In Plan Mode, read, grep, glob and the plan tools are added.',
    ],
    needs: 'bash on PATH; macOS or Linux (refused on Windows).',
    pick: 'Strong models that are at home in a shell, small prompts, minimal token overhead.',
    demo: 'karya -p --harness freehand "run the tests and fix what fails"',
  },
  {
    id: 'codemode',
    label: 'codemode',
    tag: 'in-process JavaScript',
    pitch: 'The model sees REPL and Poll and writes short scripts that call Karya\'s tools as functions.',
    sees: ['REPL', 'Poll'],
    points: [
      'One script can read, search, edit and test in a loop that would otherwise cost a model round-trip per call.',
      'Embedded clicodemode engine: no Node or Bun subprocess. Scripts are checked against tool schemas before anything runs.',
      'Every call goes through the same permission gate and hooks as a normal tool call.',
      'After 3 model-caused script failures in a row the session falls back to normal tools mid-turn.',
    ],
    needs: 'Nothing extra (embedded).',
    pick: 'Multi-step refactors and test loops where round-trips dominate.',
    demo: 'karya ask --harness codemode "rename Foo to Bar across the repo and run go test"',
  },
];

export default function HarnessTabs() {
  const [active, setActive] = useState<Harness['id']>('standard');
  const h = HARNESSES.find((x) => x.id === active)!;
  return (
    <div className="htabs">
      <div className="htabs-bar" role="tablist" aria-label="Harnesses">
        {HARNESSES.map((x) => (
          <button
            key={x.id}
            role="tab"
            id={`tab-${x.id}`}
            aria-selected={x.id === active}
            aria-controls={`panel-${x.id}`}
            onClick={() => setActive(x.id)}
          >
            {x.label}
            <small>{x.tag}</small>
          </button>
        ))}
      </div>
      <div className="htabs-body" role="tabpanel" id={`panel-${h.id}`} aria-labelledby={`tab-${h.id}`}>
        <div>
          <h3>{h.pitch}</h3>
          <ul>
            {h.points.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </div>
        <div>
          <div className="kv"><b>What the model sees</b></div>
          <div className="tools">
            {h.sees.map((t) => (
              <code key={t}>{t}</code>
            ))}
          </div>
          <p className="kv"><b>Needs:</b> {h.needs}</p>
          <p className="kv"><b>Reach for it when:</b> {h.pick}</p>
          <pre data-nocopy=""><code>{h.demo}</code></pre>
        </div>
      </div>
    </div>
  );
}
