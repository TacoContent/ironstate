---
layout: default
title: xget
parent: 👋 Handlers
nav_order: 48
---

# xget

The `xget` handler fetches GitHub release binaries with [xget](https://github.com/camalot/xget).

## Fields

| Field | Required | Default | Description |
| --- | --- | --- | --- |
| `package` | yes | - | GitHub repo in owner/name form, e.g. `camalot/xget`. |
| `args` | no | - | Extra arguments passed unchanged to `xget`. Ironstate expands `~` in `--to=` only when checking whether the target exists. |
| `state` | no | `present` | `present` / `absent` / `latest` |

Quote the entire YAML argument when needed, for example `"--to=~/.local/bin"`.
Arguments are passed directly to xget without a shell; quotes inside the YAML
string become part of the argument.
