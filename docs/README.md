# Documentation

For users:
- [`getting-started.md`](getting-started.md): models, MCP clients, SDKs, API keys, backup and upgrade.
- [`migrate-from-hindsight.md`](migrate-from-hindsight.md): checks, a side-by-side test on a copy, the switch
  from a running Hindsight server and the way back.
- [`benchmarks.md`](benchmarks.md): speed, memory and size next to Hindsight 1.3.3, and how to measure them again.
- [`deviations.md`](deviations.md): every known difference from Hindsight 1.4.0.
- [`routes.tsv`](routes.tsv): each upstream HTTP route and whether the port serves it.
- [`releases/`](releases): release notes, from v0.3.0 on.
- [`../ROADMAP.md`](../ROADMAP.md): what comes next.

For contributors and readers of the method:
- [`HOW-WE-PORTED.md`](HOW-WE-PORTED.md): how the port was built and checked, with numbers, and the project's
  terms.
- [`plan/`](plan/README.md): the phases, their tasks, gates and decisions.
- [`research/`](research): maps of the original's subsystems.
- [`reports/`](reports): phase and task reports, the evidence behind the README's numbers.
- [`catchup.md`](catchup.md) and [`catchup-log.md`](catchup-log.md): following upstream releases.
- [`port-map.tsv`](port-map.tsv): each Go symbol and the Python source it ports.
- [`../CONTRIBUTING.md`](../CONTRIBUTING.md): setting up the reference environment and running the checks.
