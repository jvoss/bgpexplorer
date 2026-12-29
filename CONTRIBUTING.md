# Contributing

Thank you for helping. Small fixes, router configurations that work, and reports
from real networks are worth as much as large features.

## Report or propose

- **A problem:** open an issue with the version, what you did, what you expected
  and what happened. If a route is shown wrongly, add what the router itself says
  about it. Replace addresses and AS numbers that others should not see.
- **A security problem:** report it privately, as [SECURITY.md](SECURITY.md) says.
- **A larger change:** open an issue first, so that nobody works in vain. For a
  small one, send the pull request.

## Set up

You need Docker, Go (the version in `go.mod`), make and
[golangci-lint](https://golangci-lint.run). Node runs in a container.

```sh
make dev       # the lab: databases, server, collectors and simulated routers
make web       # the web interface with hot reload, against the lab
make lint      # Go and web linters, type checks
make test      # every test, with coverage limits. Starts its own databases
make help      # everything else
```

[AGENTS.md](AGENTS.md) shows where things are and has the rules for the code. They
apply to everybody. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) explains the design.

## What a pull request needs

1. **One subject**, and a description that says why.
2. **Tests** with real databases and real BGP sessions, not mocks. A bug first gets
   a test that fails without the fix. Coverage stays at 85% or more.
3. **`make lint` and `make test` pass.** After a change to the API, run
   `make generate`. After a change to the chart or the compose files, run
   `make chart-test` or `make compose-test`.
4. **Documentation**, if people will notice the change.
5. **Commit messages** in the style of
   [Conventional Commits](https://www.conventionalcommits.org), such as
   `fix: keep the session when a router sends an unknown capability`.
6. **A sign-off** in each commit: `git commit -s`. With it you state that you may
   contribute the work, as the
   [Developer Certificate of Origin](https://developercertificate.org) puts it.

You may use AI tools. You answer for the result: read it, test it, and be able to
explain it.

A schema file that was part of a release never changes. Add the next one.
`scripts/schema-frozen` checks that.

## License

BGP Explorer is under the [Apache License 2.0](LICENSE). What you contribute is
under the same license, as section 5 of it says. You keep your copyright, and there
is nothing else to sign.

## How we treat each other

Be kind and assume good intent. Talk about the work, not the person. Maintainers
may remove what is hostile, and exclude who goes on with it.
