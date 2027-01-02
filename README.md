<p align="center">
  <img src="kai.webp" alt="Kai Logo" width="400">
</p>

# Kai by KaiContext

**AI code review for GitHub pull requests, and the `kai` command line.**

Kai is built by KaiContext, Inc. at [kaicontext.com](https://kaicontext.com/).
It is unrelated to other tools called Kai. To get reviews on your pull requests,
[install the Kai GitHub App](https://docs.kaicontext.com/help/reviews/first-review.html).
This repository is the source of the `kai` CLI.

Kai understands what code *means* — functions, dependencies, behavior impact —
not just which lines changed. This semantic graph powers precise CI,
context-aware IDEs, and verifiable AI coding agents.

[kaicontext.com](https://kaicontext.com/) · [atlas.kaicontext.com](https://atlas.kaicontext.com) · [Docs](https://docs.kaicontext.com) · [Contact](https://kaicontext.com/contact/)

---

## Install

```bash
# curl
curl -sSL https://get.kaicontext.com | sh

# Homebrew
brew install kaicontext/kai/kai
```

## Quick Start

```bash
kai init                      # One-shot setup: graph, MCP, account, remote
kai code                      # Launch the interactive coding experience
kai capture -m "Initial"      # Snapshot your code with a message
kai push                      # Push to atlas.kaicontext.com
kai diff                      # Semantic change impact
```

`kai code` is the single front door to Kai's interactive coding agent. On
first use it downloads its backing component to `~/.kai/bin` automatically,
then launches it — no extra setup, on any install path (curl, Homebrew, or
manual). Every flag after `code` is forwarded to the experience unchanged.

`kai init` runs a single, low-friction setup flow:

1. **Creates the semantic graph** in `.kai/` and builds the first capture.
2. **Imports git history** automatically (for repos with ≤1000 commits) — no prompt.
3. **Installs git hooks** for auto-capture on commit and auto-push on `git push`.
4. **Installs the Kai MCP server** for any detected AI coding tool (Claude Code,
   Codex). If the `kai` MCP is already registered, it's left alone; otherwise it's
   added automatically — no prompt.
5. **Signs you up for atlas.kaicontext.com** in-place: asks for your email, emails you
   a login link, you paste the token back, and Kai creates a personal org named
   after you plus a repo for the current directory. Your first push goes out at
   the end of init.

Every step runs by default. Press `Ctrl+C` to skip the account step if you'd
rather stay local; everything else is automatic.

For full command reference, see [docs/cli-reference.md](docs/cli-reference.md).

---

## MCP Server

`kai mcp serve` is an [MCP](https://modelcontextprotocol.io) server for AI coding
assistants. Its main tool runs Kai's code review on your local changes before you push,
so the assistant can fix what it finds before the pull request exists.

```bash
# Claude Code
claude mcp add kai -- kai mcp serve
```

| Tool | What it does |
|------|--------------|
| `kai_review` | Kai's review of this branch's unpushed commits plus your uncommitted work. Returns the findings with `file:line`. |
| `kai_callers`, `kai_callees`, `kai_dependents`, `kai_dependencies`, `kai_context`, `kai_impact`, `kai_tests` | Queries on the semantic graph, for checking a finding. Served when the repository has a captured graph (`kai capture`). |

`kai_review` runs on **your own model API key**. Set one of:

| Key | Models the review runs |
|-----|------------------------|
| `ANTHROPIC_API_KEY` (from the Claude Console) | Claude Haiku 4.5 (fast), Claude Sonnet 5.5 (deep) |
| `OPENROUTER_API_KEY` | the same two Claude models, through OpenRouter |
| `OPENAI_API_KEY` | GPT-5.4 mini (fast), GPT-5.4 (deep) |

With more than one set, the first in that order is used; choose with `--local-provider`
(or the tool's `provider` argument). A Claude or ChatGPT subscription sign-in is not an
API key and is refused. Your diff, the review and the key are not sent to Kai. The fast
review (the default) costs a few cents; a deep review returns its estimated cost first and
runs only after you agree. Every review has a spending cap.

The same review is available from the terminal:

```bash
kai review-commit --local             # fast review of unpushed + uncommitted work
kai review-commit --local --estimate  # what it would cost, without running it
kai review-commit --local --deep      # grounded review (needs `kai capture`); asks first
kai review-commit --local --local-provider openai   # run on OPENAI_API_KEY
```

A local review runs every stage on one vendor's models, so it is not the same set of
reviewers as Kai's review on the pull request, which remains the check of record. The
review's prompts are tuned on Claude; a review on the GPT models has not been benchmarked.

---

## Bring Your Own Model

Kai's agentic coding experience (`kai code`) uses kailab as the default LLM provider — you sign in with `kai auth login` and the server holds the upstream key. If you'd rather use your own API key (or a local model), set `KAI_PROVIDER` and the matching key.

Kailab credentials are still used for sync, shared safety gates, and team features when present, regardless of which LLM provider you pick.

### Anthropic (direct)

```bash
export KAI_PROVIDER=anthropic
export ANTHROPIC_API_KEY=sk-ant-...
kai code
```

Same wire shape and prompt-caching behavior as kailab. Costs and rate limits are billed to your Anthropic account.

### OpenAI / OpenAI-compatible

```bash
export KAI_PROVIDER=openai
export OPENAI_API_KEY=sk-...
export KAI_OPENAI_MODEL=gpt-4o
kai code
```

Works with OpenAI, Together, Groq, OpenRouter, and any endpoint that speaks the `chat.completions` protocol. **No prompt caching** — every turn re-sends the conversation at full cost. Expect 5–10× the per-session cost of an equivalent Anthropic run.

### Local models (Ollama, vLLM, LM Studio)

```bash
# `openai-compatible` (or `local`) is an alias for `openai` —
# more honest about the fact that the endpoint isn't actually
# OpenAI. Same wire protocol, different vendor.
export KAI_PROVIDER=openai-compatible
export KAI_OPENAI_BASE_URL=http://localhost:11434/v1
export KAI_OPENAI_MODEL=llama3.1:70b
kai code
```

`OPENAI_API_KEY` is optional for endpoints that don't require auth. Tool-use quality varies sharply by model — pick one that natively supports the OpenAI tool-call protocol (Llama 3.1 70B+, Qwen 2.5 32B+, Hermes-tuned models). Smaller models often emit tool calls as text, which Kai can extract with limited fidelity (set `KAI_OPENAI_TOOL_FORMAT=hermes|llama3` to opt into a specific text format).

### Provider tradeoffs

|                 | kailab        | Anthropic direct | OpenAI / compat | Local         |
|-----------------|---------------|------------------|-----------------|---------------|
| Setup           | `kai auth login` | API key       | API key         | Local server  |
| Prompt caching  | Yes (server)  | Yes              | No              | No            |
| Per-session cost | Lowest       | Low              | ~5–10× higher   | Free (compute) |
| Tool-use fidelity | High        | High             | High            | Varies by model |
| Sync + team gates | Yes         | Only if logged into kailab | Only if logged into kailab | Only if logged into kailab |

### Environment variables

| Variable                   | Purpose                                        |
|----------------------------|------------------------------------------------|
| `KAI_PROVIDER`             | `kailab` (default), `anthropic`, or `openai`. Aliases: `openai-compatible` / `oai-compat` / `local` for `openai`; `anthropic-direct` / `claude` for `anthropic`. |
| `ANTHROPIC_API_KEY`        | Required for `anthropic`                       |
| `KAI_ANTHROPIC_BASE_URL`   | Override Anthropic endpoint (rare)             |
| `KAI_ANTHROPIC_MODEL`      | Override default model on Anthropic            |
| `OPENAI_API_KEY`           | Used by `openai` (optional for local)          |
| `KAI_OPENAI_BASE_URL`      | OpenAI-compatible endpoint URL                 |
| `KAI_OPENAI_MODEL`         | Override default model on OpenAI               |
| `KAI_OPENAI_TOOL_FORMAT`   | `raw` (default), `hermes`, or `llama3`         |
| `KAI_MAX_SESSION_COST_USD` | Pause and prompt before exceeding this cap     |

Run `kai auth status` to see which provider is active and whether kailab sync is connected.

→ Full reference, troubleshooting, and per-provider model recommendations: [docs.kaicontext.com/bring-your-own-model](https://docs.kaicontext.com/bring-your-own-model.html)

---

## Code Reviews

Kai reviews are anchored to semantic changesets, not line diffs.

```bash
kai review open --title "Add auth middleware"   # Create a review
kai push                                         # Push to atlas.kaicontext.com
kai fetch --review abc123                        # Sync comments from web
kai review comments abc123                       # View inline comments locally
```

On the web, reviews show semantic diffs (what functions changed, not just which lines), inline commenting, and one-click merge that updates `snap.main`.

---

## CI Integration

Kai CI runs workflows defined in `.kailab/workflows/` with semantic checkout, parallel jobs, and 30-minute default timeouts.

```bash
kai ci runs                   # List CI runs
kai ci logs 42                # View logs for run #42
kai ci cancel 42              # Cancel a run
kai capture -m "Fix bug"      # Message shows as CI run headline
```

Email notifications on pipeline completion are sent to the snapshot author via Postmark.

---

## What Kai Builds

For every capture, Kai constructs a queryable semantic model:

| Layer | What It Captures |
|-------|----------------|
| **Functions & methods** | Signatures, bodies, call graphs |
| **Dependencies** | Module relationships, imports, data flow |
| **Behavior changes** | What actually changed in meaning, not just text |
| **Test coverage** | Which tests cover which source files (static + transitive) |

This graph is immutable, content-addressed, and designed for machine reasoning.

---

## Use Cases

### Selective CI
Kai determines which tests actually need to run based on behavioral impact,
not file diffs. Result: 80% CI time reduction for early users.

### AI Code Context
12 MCP tools give AI assistants structured access to your codebase's
dependency graph, call graph, impact analysis, and test coverage.

### Code Reviews
Semantic diff shows *what changed* (function added, condition modified, API changed)
instead of raw line diffs. Inline comments anchored to symbols, not lines.

### Verified AI Agents
Agent proposes edit → Kai validates impact →
agent executes with proof, not generation with hope.

---

## Language Support

Kai uses [tree-sitter](https://tree-sitter.github.io/) for parsing and builds semantic graphs for 9 languages.
Each language is validated with end-to-end tests against real open-source projects:

| Language | Symbols | Callers/Callees | Dependencies | Tests | Impact | E2E Fixtures |
|----------|---------|-----------------|--------------|-------|--------|-------------|
| **Go** | functions, methods, interfaces, structs | cross-package via import aliases | Go package resolution | same-dir `_test.go` + transitive | via dependency graph | [chi](https://github.com/go-chi/chi), [lo](https://github.com/samber/lo) |
| **Rust** | functions, structs, enums, traits, impl methods, macros | cross-file via exports | `crate::`, `super::`, `self::`, `mod`, wildcards | filename pattern matching for integration tests | via dependency graph | [just](https://github.com/casey/just), [miniserve](https://github.com/svenstaro/miniserve) |
| **TypeScript/JavaScript** | functions, classes, methods, variables | via imports | relative + workspace resolution | `*.test.ts`, `__tests__/` patterns | via dependency graph | — |
| **Python** | functions, classes, methods | via imports | dotted module resolution | `test_*.py`, `*_test.py` patterns | via dependency graph | — |
| **Ruby** | methods, classes, modules | via exports | `require`, `require_relative`, Zeitwerk autoload | `*_spec.rb`, `*_test.rb` patterns | via dependency graph | — |
| **SQL** | — | — | — | — | — | — |
| **PHP** | functions, classes, methods | — | — | — | — | — |
| **C#** | functions, classes, methods | — | — | — | — | — |

92 E2E tests across Go, Rust, and push completeness, all passing.

---

## Architecture

The Kai CLI is open source under Apache 2.0. The core engine (`kai-core`) ships
as a prebuilt module statically linked into the `kai` binary you download; the
server components are distributed separately. Kai Cloud is the hosted version —
managed infrastructure on top of the same engine.

```
kai capture → local semantic graph (SQLite)
kai push    → atlas.kaicontext.com (Postgres + GCS)
                ├── File viewer with search, language breakdown
                ├── CI with SSE live updates
                ├── Code reviews with semantic diffs
                └── Email notifications (Postmark)
```

---

## License

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

See [LICENSE](LICENSE).

---

## Community & Contributing

- [Issues](https://github.com/kaicontext/kai-cli/issues)
- [Contact us](https://kaicontext.com/contact/)
- [Contributing guidelines](CONTRIBUTING.md)
