# Hindsight's 1.4.1 SDK test suites on the port

Run on 2026-12-24 with v0.13.2, on macOS. **Every test has the same outcome on Hindsight 1.4.1 and on the port.**

| Suite of tag v1.4.1 | Hindsight 1.4.1 | Port |
|---|---|---|
| Go | 22 passed | 22 passed |
| Python | 329 passed, 12 failed, 5 errors | the same |
| TypeScript | 168 passed, 6 failed | the same |

The failures belong to the test setup, so they show on both: its fake chat model gives no structured output, its fake
embeddings do not find a fact by a question, and knowledge banks are switched off. In the [system tests](systest-1.4.1.md), which
use Hindsight's Python client, those features pass on the port.

Each server had a database of its own, and the port did all the work itself, retain and reflect included. The Rust client was not
run.
