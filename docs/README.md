# Akvarelo documentation

| Document | What it covers |
| --- | --- |
| [project.md](project.md) | Goal, scope, milestones |
| [architecture.md](architecture.md) | Parts, data, network list, interfaces to other tools |

Deployment as a VM lives in the [appliance](https://github.com/akvarelo/appliance)
repository, firewall rule analysis in
[Akvokluzo](https://github.com/akvarelo/akvokluzo).

Rules for this folder:

- Docs describe *what* and *why*. Code and configuration stay short and carry
  only the comments needed to read them.
- One topic per file. When a decision changes, change the doc in the same
  commit.
- Examples use the documentation addresses of RFC 5737 (`192.0.2.0/24`,
  `198.51.100.0/24`, `203.0.113.0/24`) and generic names
  (`dc01`, `fw01`, `example.com`). Private ranges only where the code has to
  tell internal from external: tests and demo data.
- Open questions are listed at the end of each document, not scattered.
