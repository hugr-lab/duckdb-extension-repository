# Contributing to kista

Thank you for helping with kista. Bug reports, questions and pull requests are welcome.

## Before you start

- **Open an issue first** for anything larger than a small fix - a feature, a change in behaviour, a new storage or
  key source - so we agree on the approach before you write the code. A small fix (a typo, a clear bug with its
  test) can go straight to a pull request.
- A feature is described in a short spec under [`specs/`](specs/README.md), written and reviewed before the code.
  A change in behaviour updates its page of the docs site (`website/`) in the same pull request.
- Every change lands with tests: `make test` and `make lint`, and the DuckDB end-to-end cases (`make e2e-build`,
  then `make e2e`) where DuckDB is involved; every target runs with `GOWORK=off`.
- A security problem is reported privately, through the repository's **Security > Report a vulnerability** - never
  in a public issue.

## Developer Certificate of Origin

kista is licensed under the Apache License, Version 2.0 ([LICENSE](LICENSE)), and contributions come in under the
same licence. We ask for no contributor licence agreement; instead each commit is signed off: a `Signed-off-by:`
line in a commit's message certifies the [Developer Certificate of Origin 1.1](DCO) for that commit - in short, that
you wrote the change or otherwise have the right to submit it under the project's open source licence, and that the
record of it is public. This summary is not the certificate: read the [DCO](DCO), it is short.

Sign off each commit with `-s`; git adds the line from your `user.name` and `user.email`:

```sh
git commit -s -m "Fix the thing"
# the message ends with:
# Signed-off-by: Jane Doe <jane@example.com>
```

Forgot it? Sign off what you have and push again:

```sh
git commit --amend -s --no-edit       # the last commit
git rebase --signoff HEAD~3           # the last three commits (the check's message names the exact base)
git push --force-with-lease
```

A check on every pull request (`.github/workflows/dco.yml`) names each commit without a sign-off. Pull requests by
the maintainer and by bots are not checked.
