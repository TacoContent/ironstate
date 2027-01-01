---
layout: default
title: 💙 Contributing
nav_order: 99
---

{% include CONTRIBUTING.md %}

## Windows release resources

GoReleaser generates architecture-specific Windows resources with `go tool
goversioninfo`. The metadata, multi-size icon, and application manifest are
maintained in `winres/`; release version strings and numeric version components
are supplied by GoReleaser. Run `task build-snapshot` to exercise release builds.
