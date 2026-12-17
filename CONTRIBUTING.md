# Contributing to Knoll

Thank you for your help. This page tells you how to report a problem, ask for a feature, and send a change.

By taking part, you agree to obey the [Code of Conduct](CODE_OF_CONDUCT.md).

## Report a bug or ask for a feature

- Search the open issues first.
- Use the issue templates. Give the Knoll version (`knoll --version`), the OS, the runtime and the steps to make the problem happen again.
- Do not report a security problem in a public issue. See [SECURITY.md](SECURITY.md).

## Send a change

1. For a large change, open an issue first, so that we can agree on the design.
2. Fork the repository and make a branch from `main`.
3. Set up the tools. See [docs/development.md](docs/development.md).
4. Make the change. Keep one topic in each pull request.
5. Run the tests and the linters on your machine:

   ```sh
   make test
   make lint
   ```

6. Update the documentation and `CHANGELOG.md` (section "Unreleased") when the behavior changes.
7. Open a pull request and fill in the template.

The GitHub Actions workflows do not run on a pull request from a fork. So the local test run in step 5 is necessary. A maintainer runs the checks before a merge.

## Rules for code

- Read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) first. It is the contract between the parts of the code. Change it before you change an interface.
- Go: format with `gofmt`. `go vet ./...` must pass.
- UI: use Bun only (`bun install`, `bun run ...`). Do not use npm, yarn, pnpm or Node.js. Type check and lint must pass with no warnings.
- Add tests for new behavior. Tests run on your machine, with no network access to outside services.
- Use the terms of the architecture page: den, node, runtime, relay, team, profile, link. Obey its naming rule in code, UI and docs.
- Dependencies: use only versions that are at least 7 days old. Dependabot waits 7 days before it proposes a version update (security updates come at once), and `ui/bunfig.toml` makes `bun install` skip npm versions younger than 7 days. For Go modules, check the release date before `go get`.

## Rules for documentation

Write documentation, UI text and error messages in ASD-STE100 Simplified Technical English:

- Use short sentences and active voice.
- Use simple tenses.
- Give each instruction its own sentence.
- Use one name for one thing.

## License of contributions

Knoll uses the [Apache License 2.0](LICENSE). Section 5 of the license applies to your contributions: what you submit for inclusion is under the same license, with no other terms. Do not submit code that you cannot license this way.
