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

## The development loop

The maintainers use this loop with AI agents, and an outside contributor follows [Send a change](#send-a-change) instead.

Every issue, task or goal in this repository goes through this loop. One **manager** subagent owns one item from start to merge.

The main agent never implements, researches, reviews or does any other work. It only starts the relevant managers and reports their results and questions to the maintainer. It does not follow each round.

### Roles

Each role is a separate subagent. Nobody reviews, tests or verifies their own work.

| Role | What it does | What it does not do |
|---|---|---|
| **Manager** | Owns one item. Starts the other roles, decides what happens to each finding, and merges. | Write code or review it. |
| **Implementer** | Writes the change, its tests and its docs on a branch in its own git worktree. Fixes the findings that the manager selects. | Decide which findings count. |
| **Code reviewer** | Reads the diff and the code around it: correctness, edge cases, design, missing tests, fit with [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). | Change code. |
| **Security reviewer** | Reads the same diff for security only: authentication, permissions, team and den isolation, secrets, input handling, network exposure. | Change code. |
| **Tester** | Runs the change for real: the tests, then the behavior that the issue describes, its edge cases and its error paths. | Change code. |
| **Verifier** | Checks each finding of the two reviewers and the tester against the code. Marks it confirmed, wrong or duplicate, with evidence and a severity. | Add a fix or decide what to fix. |

### Steps

1. **Implement.** The implementer makes the change and runs the checks that cover it.
2. **Check, in parallel.** The code reviewer, the security reviewer and the tester start together on the same commit. None of them sees the findings of the others.
3. **Verify.** When all three are done, the verifier examines all their findings.
4. **Decide.** The manager gives every finding exactly one result:
   - **Fix**: the finding is real and worth a change.
   - **Skip**: the finding is wrong, or too small to matter. The manager records the reason in one line.
   - **Ask the maintainer**: the finding needs a substantial decision. Examples are product behavior, a breaking change, a security trade-off, a new dependency or a large increase in scope.
   - **File**: the finding is real and needs a fix, but it does not belong to this item or it needs its own issue. The manager opens a new GitHub issue and records its number. The new issue goes through its own loop, and it does not block this item.
5. **Fix and repeat.** The same implementer fixes the selected findings. Then the loop starts again at step 2 on the new commit. The manager decides for each new round which kind it is, and records the reason in one line:
   - **Full round**: all three checks on the full change.
   - **Light round**: one reviewer (code or security, the one that fits the fixes) and the tester check only the fixes and what they can break. This is possible only when every finding that was fixed is low. The verifier runs only when they find something. In doubt, the manager takes a full round.
6. **Merge.** When a round leaves nothing to fix and nothing to ask, the manager merges the change.

### Rules of the loop

- The loop of an item ends in two ways only: the change is merged, or the item waits for an answer from the maintainer. After the answer, the loop continues.
- A question to the maintainer gives the options, their costs and a recommendation. One item that waits does not stop the other items.
- Every change after a check needs a new round, also a small one. Merge only the commit that passed the last round, and only when its CI is green.
- A rebase on `main` is not a change when its only conflicts are in `CHANGELOG.md` or the docs. Then only the tester and the CI run again.
- Items run in parallel when they do not change the same code. Otherwise, run them one after the other. At most 4 loops run at the same time.
- File only a finding that the verifier confirmed, and search the open issues for a duplicate first. A problem that this change causes is never filed: fix it or ask.
- The repository is public. Do not file a security problem as a public issue. Use a private security advisory (see [SECURITY.md](SECURITY.md)) and tell the maintainer.
- Every commit in the loop has the maintainer as author and committer, and a signature.
- The other rules on this page also apply to every change in the loop: `make test`, `make lint`, the docs and the "Unreleased" section of `CHANGELOG.md`.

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
