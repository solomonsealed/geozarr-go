# CI runs per pull request update

Issue [#32](https://github.com/solomonsealed/geozarr-go/issues/32) checks whether running CI once per pull request update ([#24](https://github.com/solomonsealed/geozarr-go/issues/24) here,
icechunk-go [#67](https://github.com/solomonsealed/icechunk-go/issues/67)) stopped the duplicate branch push runs without delaying the
results reviewers wait for. This file records the method, the first
measurement and what remains.

## Measuring

```sh
scripts/ci-runs.py solomonsealed/geozarr-go#24 solomonsealed/icechunk-go#67 \
  --load solomonsealed/zarr-go,solomonsealed/icechunk-utm,solomonsealed/copc-go,solomonsealed/geotiff-go
```

Each `OWNER/REPO#PR` names a merged pull request that changed a repository's
CI. The script reads that repository's `ci.yml` runs and jobs with `gh api`,
which must be signed in, and prints the tables under [Results](#results). It
only reads. `--count` sets the window size (10), and `--load` lists the other
repositories whose jobs share the account's macOS runners. It needs Python 3.8
or later and nothing outside the standard library.

- **Update**: a head commit of a pull request, as a `pull_request` run tested
  it. Its time is when that run was created, seconds after the push or the
  opening of the pull request.
- **Windows**: the ten updates before the change merged, and the first ten
  after. The updates of the change's own pull request are in neither.
- **Matching push run**: a `push` run of the same workflow in the same
  repository, on the pull request's head branch, at the same SHA. Runs on the
  default branch and on tags don't count.
- **Queue time**: a job's start minus its creation, for the jobs a runner
  picked up, in the pull request runs and the matching push runs. The jobs
  no runner picked up are counted by the reason their annotations give:
  superseded ("Canceling since a higher priority waiting request for
  `<group>` exists") or no runner ("The job was not acquired by Runner of
  type hosted even after multiple attempts").
- **Time to a result**: from the update to a job's first success or failure
  in the pull request runs, reruns included. Only pull request runs test the
  merge with the base branch, so push runs don't count. *To all checks* is
  the last job's result, the one a reviewer waits for. An update whose
  result never came is *superseded* if a newer update to its pull request
  cancelled it, *pending* while a job is queued or running, and *missing*
  otherwise; the medians leave all three out.
- **macOS jobs waiting**: with `--load`, the macOS jobs of every workflow in
  the measured and listed repositories that were waiting for a runner when
  each update's first macOS jobs were queued.

## Findings, 2026-12-17

geozarr-go has ten updates on each side of [#24](https://github.com/solomonsealed/geozarr-go/issues/24), and icechunk-go has ten
before [#67](https://github.com/solomonsealed/icechunk-go/issues/67) and two after it. Neither repository has merged its verification
change ([#29](https://github.com/solomonsealed/geozarr-go/issues/29), icechunk-go [#50](https://github.com/solomonsealed/icechunk-go/issues/50)), so the sample the issue asks for, ten
consecutive updates after both, has not started: see [Remaining](#remaining).

| | geozarr-go before | geozarr-go after | icechunk-go before | icechunk-go after |
|---|---|---|---|---|
| Updates | 10 | 10 | 10 | 2 |
| With a matching push run | 10 | 0 | 10 | 0 |
| macOS jobs per update | 4 | 1 | 2 | 1 |
| Median macOS queue, min | 21.9 | 55.8 | 35.1 | 27.5 |
| Median macOS jobs waiting, account (this repo) | 12 (4) | 21 (2.5) | 20.5 (5.5) | 29 (6.5) |
| Median to Ubuntu result, min | 1.6 | 2.1 | 7.4 | 6.3 |
| Median to all checks, min | 32.0 | 63.2 | 60.6 | 52.8 |
| Updates missing a result, no runner | 2 | 0 | 4 | 0 |

- **The duplicates are gone.** Before, every update in both repositories
  also ran as a branch push. After, none did, and no branch push run has
  started in either repository since its change. A geozarr-go update now
  asks for one macOS job (`consistency`) instead of four.
- **Newer updates cancel only their own pull request's runs.** Three runs
  were superseded, and each annotation names the run's own group: `ci-39`
  for [#39](https://github.com/solomonsealed/geozarr-go/issues/39), and `ci-45` twice for [#45](https://github.com/solomonsealed/geozarr-go/issues/45). No run was cancelled from another pull
  request's group, and no push to main was superseded. Every update in the
  sample targets main, so a stacked pull request is still to be checked.
- **The slowdown is the macOS queue.** The Ubuntu result arrives in about
  two minutes either way; the job runs for a median 1.4 min before and 1.5
  after. `consistency` runs for 7.1 and 7.6 min, but waited a median 55.8
  min for a runner after the change and 21.9 before. When geozarr-go's macOS
  jobs were queued, a median 21 macOS jobs were already waiting across the
  account, against 12 before, while geozarr-go's own fell from 4 to 2.5: the
  other repositories were busier. GitHub annotated the waiting jobs: "Due to
  capacity constraints, jobs targeting macOS arm64 runners may experience
  longer queue times." The two windows fall at different times, so their
  times can't isolate the change; the jobs per update can.
- **Merges to main are half of geozarr-go's macOS demand.** Since
  [#24](https://github.com/solomonsealed/geozarr-go/issues/24), 18 pushes to main and 18 pull request runs each asked for one
  `consistency` job. Nine merges between 16:45 and 16:49 UTC queued nine at
  once, and five of those were cancelled after about 2¾ hours without a
  runner.
- **The jobs run on their intended events.** Pull request runs and pushes
  to main run `test (ubuntu-latest)`, which replays the recorded Python
  answers, and the live `consistency` comparison. No `schedule` or
  `workflow_dispatch` run has happened since [#24](https://github.com/solomonsealed/geozarr-go/issues/24) merged, so neither has
  `test (macos-latest)`. The first nightly run is due on 2026-12-18 at 03:43
  UTC.

### Coverage to restore

Before any discussion of required checks:

- The live comparison never ran for six commits on main, cancelled for want
  of a runner: `5d33a252` (run [50000926888](https://github.com/solomonsealed/geozarr-go/actions/runs/50000926888)), `d1837a52` ([50105055645](https://github.com/solomonsealed/geozarr-go/actions/runs/50105055645)),
  `87d73740` ([50105309753](https://github.com/solomonsealed/geozarr-go/actions/runs/50105309753)), `ca1cbb0f` ([50105387619](https://github.com/solomonsealed/geozarr-go/actions/runs/50105387619)), `2f1bff9c`
  ([50105453423](https://github.com/solomonsealed/geozarr-go/actions/runs/50105453423)) and `3884c9a2` ([50105634160](https://github.com/solomonsealed/geozarr-go/actions/runs/50105634160)). Later commits on main passed it
  (`613c0a23`, `4608468d`, `59a662c0`, `e8b85503`), so the code on main has
  been compared; `gh run rerun <run> --failed` would fill in the individual
  commits.
- [#43](https://github.com/solomonsealed/geozarr-go/issues/43) lost the comparison for `3f2b5696` the same way; its next commit,
  `8d1beb9c`, passed. [#45](https://github.com/solomonsealed/geozarr-go/issues/45) merged while the comparison of its last commit,
  `7c69cbf0` (run [50151300903](https://github.com/solomonsealed/geozarr-go/actions/runs/50151300903)), was still queued; its merge commit,
  `e8b85503`, passed.
- `test (macos-latest)` has not run since [#24](https://github.com/solomonsealed/geozarr-go/issues/24) merged. Check that the first
  nightly run runs it.

### Shared job or local workflows

Keep the workflows local. What the two repositories share is the trigger and
concurrency block, and a reusable workflow can't carry the triggers: each
caller keeps its own `on:`. Their jobs differ. geozarr-go's live comparison
has to run on arm64 macOS, where its recordings were made; icechunk-go's runs
on Ubuntu, and icechunk-go keeps its macOS tests on pull requests. A shared
workflow would add a cross-repository reference to pin and review ([#31](https://github.com/solomonsealed/geozarr-go/issues/31)) for a
few lines of YAML. Revisit once [#29](https://github.com/solomonsealed/geozarr-go/issues/29) and icechunk-go [#50](https://github.com/solomonsealed/icechunk-go/issues/50) have put each
repository's checks behind `./scripts/check`.

## Remaining

- The issue's sample starts once [#29](https://github.com/solomonsealed/geozarr-go/issues/29) and icechunk-go [#50](https://github.com/solomonsealed/icechunk-go/issues/50) have both merged:
  ten consecutive updates across both repositories, including both, and a
  stacked pull request. Rerun the script with the pull requests that close
  them as the changes. At this measurement 3 updates had followed both trigger changes
  (geozarr-go 1, icechunk-go 2), 7 short of ten, and none had followed the
  verification changes.
- Post the findings table on [#32](https://github.com/solomonsealed/geozarr-go/issues/32).

## Results

Data as of 2026-12-17T21:55:17Z; workflow `ci.yml`; times in minutes.

| Repo | Change | Merged | Updates before | Updates after |
|---|---|---|---|---|
| solomonsealed/geozarr-go | [#24](https://github.com/solomonsealed/geozarr-go/pull/24) | 2026-12-17T07:27:27Z | 10 | 18 |
| solomonsealed/icechunk-go | [#67](https://github.com/solomonsealed/icechunk-go/pull/67) | 2026-12-17T20:39:48Z | 10 | 2 (8 short) |

Updates after every change merged (2026-12-17T20:39:48Z): 3 of 10; solomonsealed/geozarr-go 1, solomonsealed/icechunk-go 2.

### Summary

| Repo | Window | Updates | With a matching push run | macOS jobs requested per update | Median queue, Ubuntu | Median queue, macOS | Median macOS jobs waiting at queue time (account / this repo) | Jobs never started (superseded / no runner / other) | Median to Ubuntu result | Median to all checks | Superseded | Pending | Missing |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| solomonsealed/geozarr-go | before | 10 | 10 | 4.0 | 0.1 (n=22) | 21.9 (n=33) | 12.0 / 4.0 (n=20) | 0 / 11 / 0 | 1.6 | 32.0 | 0 | 0 | 2 |
| solomonsealed/geozarr-go | after | 10 | 0 | 1.0 | 0.2 (n=10) | 55.8 (n=9) | 21.0 / 2.5 (n=10) | 1 / 0 / 0 | 2.1 | 63.2 | 1 | 0 | 0 |
| solomonsealed/icechunk-go | before | 10 | 10 | 2.0 | 0.5 (n=46) | 35.1 (n=13) | 20.5 / 5.5 (n=10) | 0 / 9 / 0 | 7.4 | 60.6 | 0 | 0 | 4 |
| solomonsealed/icechunk-go | after | 2 | 0 | 1.0 | 0.3 (n=6) | 27.5 (n=2) | 29.0 / 6.5 (n=2) | 0 / 0 / 0 | 6.3 | 52.8 | 0 | 1 | 0 |

### Median time to each job's result, and its run time

| Repo | Window | consistency | gcsstore | icechunk-python | test (macos-latest) | test (ubuntu-latest) |
|---|---|---|---|---|---|---|
| solomonsealed/geozarr-go | before | 33.0 / 7.1 (n=10) | – | – | 19.1 / 2.7 (n=8) | 1.6 / 1.4 (n=10) |
| solomonsealed/geozarr-go | after | 63.2 / 7.6 (n=9) | – | – | – | 2.1 / 1.5 (n=9) |
| solomonsealed/icechunk-go | before | – | 6.0 / 2.6 (n=1) | 6.1 / 5.5 (n=10) | 60.6 / 6.6 (n=6) | 7.4 / 6.2 (n=10) |
| solomonsealed/icechunk-go | after | – | 2.3 / 1.6 (n=2) | 6.3 / 5.7 (n=2) | 52.8 / 8.3 (n=1) | 5.7 / 5.3 (n=2) |

### Updates

| Repo | Window | PR | Base | Head | Created | Runs | To Ubuntu result | To all checks | State |
|---|---|---|---|---|---|---|---|---|---|
| solomonsealed/geozarr-go | before | [#2](https://github.com/solomonsealed/geozarr-go/pull/2) | main | `4c464051` | 2026-12-16T21:16:29Z | [pull_request 49906913987](https://github.com/solomonsealed/geozarr-go/actions/runs/49906913987), [push 49906897836](https://github.com/solomonsealed/geozarr-go/actions/runs/49906897836) | 2.2 | – | missing |
| solomonsealed/geozarr-go | before | [#2](https://github.com/solomonsealed/geozarr-go/pull/2) | main | `054deded` | 2026-12-16T22:00:47Z | [pull_request 49915628653](https://github.com/solomonsealed/geozarr-go/actions/runs/49915628653), [push 49915609209](https://github.com/solomonsealed/geozarr-go/actions/runs/49915609209) | 1.2 | 34.6 | ok |
| solomonsealed/geozarr-go | before | [#8](https://github.com/solomonsealed/geozarr-go/pull/8) | main | `78978918` | 2026-12-16T22:20:31Z | [pull_request 49919521584](https://github.com/solomonsealed/geozarr-go/actions/runs/49919521584), [push 49919506731](https://github.com/solomonsealed/geozarr-go/actions/runs/49919506731) | 1.3 | 7.0 | ok |
| solomonsealed/geozarr-go | before | [#9](https://github.com/solomonsealed/geozarr-go/pull/9) | main | `a781e7b7` | 2026-12-16T22:57:32Z | [pull_request 49926341211](https://github.com/solomonsealed/geozarr-go/actions/runs/49926341211), [push 49926329206](https://github.com/solomonsealed/geozarr-go/actions/runs/49926329206) | 1.9 | 29.1 | ok |
| solomonsealed/geozarr-go | before | [#10](https://github.com/solomonsealed/geozarr-go/pull/10) | main | `884e2435` | 2026-12-16T23:49:23Z | [pull_request 49935322750](https://github.com/solomonsealed/geozarr-go/actions/runs/49935322750), [push 49933779222](https://github.com/solomonsealed/geozarr-go/actions/runs/49933779222) | 1.5 | 21.1 | ok |
| solomonsealed/geozarr-go | before | [#13](https://github.com/solomonsealed/geozarr-go/pull/13) | main | `c7a32899` | 2026-12-17T00:07:40Z | [pull_request 49938276533](https://github.com/solomonsealed/geozarr-go/actions/runs/49938276533), [push 49938243139](https://github.com/solomonsealed/geozarr-go/actions/runs/49938243139) | 2.7 | 35.2 | ok |
| solomonsealed/geozarr-go | before | [#25](https://github.com/solomonsealed/geozarr-go/pull/25) | main | `dde893c9` | 2026-12-17T07:20:07Z | [pull_request 49999766237](https://github.com/solomonsealed/geozarr-go/actions/runs/49999766237), [push 49999709046](https://github.com/solomonsealed/geozarr-go/actions/runs/49999709046) | 1.4 | 38.0 | ok |
| solomonsealed/geozarr-go | before | [#26](https://github.com/solomonsealed/geozarr-go/pull/26) | main | `5efdac20` | 2026-12-17T07:22:30Z | [pull_request 50000129072](https://github.com/solomonsealed/geozarr-go/actions/runs/50000129072), [push 50000121928](https://github.com/solomonsealed/geozarr-go/actions/runs/50000121928) | 1.6 | 29.4 | ok |
| solomonsealed/geozarr-go | before | [#27](https://github.com/solomonsealed/geozarr-go/pull/27) | main | `02ffb2dc` | 2026-12-17T07:25:28Z | [pull_request 50000582564](https://github.com/solomonsealed/geozarr-go/actions/runs/50000582564), [push 50000543008](https://github.com/solomonsealed/geozarr-go/actions/runs/50000543008) | 1.1 | – | missing |
| solomonsealed/geozarr-go | before | [#28](https://github.com/solomonsealed/geozarr-go/pull/28) | main | `de43361e` | 2026-12-17T07:26:41Z | [pull_request 50000759443](https://github.com/solomonsealed/geozarr-go/actions/runs/50000759443), [push 50000665751](https://github.com/solomonsealed/geozarr-go/actions/runs/50000665751) | 1.8 | 132.9 | ok |
| solomonsealed/geozarr-go | after | [#34](https://github.com/solomonsealed/geozarr-go/pull/34) | main | `7d4ed3a7` | 2026-12-17T07:52:35Z | [pull_request 50004630944](https://github.com/solomonsealed/geozarr-go/actions/runs/50004630944) | 3.9 | 58.6 | ok |
| solomonsealed/geozarr-go | after | [#35](https://github.com/solomonsealed/geozarr-go/pull/35) | main | `3fcc9ded` | 2026-12-17T07:52:41Z | [pull_request 50004646766](https://github.com/solomonsealed/geozarr-go/actions/runs/50004646766) | 2.2 | 97.8 | ok |
| solomonsealed/geozarr-go | after | [#36](https://github.com/solomonsealed/geozarr-go/pull/36) | main | `3c8de7cf` | 2026-12-17T07:52:46Z | [pull_request 50004658016](https://github.com/solomonsealed/geozarr-go/actions/runs/50004658016) | 2.1 | 76.8 | ok |
| solomonsealed/geozarr-go | after | [#37](https://github.com/solomonsealed/geozarr-go/pull/37) | main | `73276ab6` | 2026-12-17T16:23:04Z | [pull_request 50100110391](https://github.com/solomonsealed/geozarr-go/actions/runs/50100110391) | 1.6 | 8.5 | ok |
| solomonsealed/geozarr-go | after | [#38](https://github.com/solomonsealed/geozarr-go/pull/38) | main | `7e807e92` | 2026-12-17T16:26:57Z | [pull_request 50100977129](https://github.com/solomonsealed/geozarr-go/actions/runs/50100977129) | 1.6 | 63.2 | ok |
| solomonsealed/geozarr-go | after | [#39](https://github.com/solomonsealed/geozarr-go/pull/39) | main | `b7b41268` | 2026-12-17T16:27:47Z | [pull_request 50101157048](https://github.com/solomonsealed/geozarr-go/actions/runs/50101157048) | – | – | superseded |
| solomonsealed/geozarr-go | after | [#39](https://github.com/solomonsealed/geozarr-go/pull/39) | main | `6d965a58` | 2026-12-17T16:29:01Z | [pull_request 50101417943](https://github.com/solomonsealed/geozarr-go/actions/runs/50101417943) | 1.8 | 100.0 | ok |
| solomonsealed/geozarr-go | after | [#40](https://github.com/solomonsealed/geozarr-go/pull/40) | main | `f0cd2c34` | 2026-12-17T16:29:07Z | [pull_request 50101439251](https://github.com/solomonsealed/geozarr-go/actions/runs/50101439251) | 3.0 | 103.8 | ok |
| solomonsealed/geozarr-go | after | [#41](https://github.com/solomonsealed/geozarr-go/pull/41) | main | `97bc0a84` | 2026-12-17T16:36:34Z | [pull_request 50103080738](https://github.com/solomonsealed/geozarr-go/actions/runs/50103080738) | 2.1 | 40.5 | ok |
| solomonsealed/geozarr-go | after | [#42](https://github.com/solomonsealed/geozarr-go/pull/42) | main | `73a00782` | 2026-12-17T16:39:09Z | [pull_request 50103630753](https://github.com/solomonsealed/geozarr-go/actions/runs/50103630753) | 4.5 | 59.2 | ok |
| solomonsealed/icechunk-go | before | [#57](https://github.com/solomonsealed/icechunk-go/pull/57) | main | `5bb43cbd` | 2026-12-17T07:50:34Z | [pull_request 50004330372](https://github.com/solomonsealed/icechunk-go/actions/runs/50004330372), [push 50004324928](https://github.com/solomonsealed/icechunk-go/actions/runs/50004324928) | 19.7 | 36.2 | ok |
| solomonsealed/icechunk-go | before | [#58](https://github.com/solomonsealed/icechunk-go/pull/58) | main | `0481edf5` | 2026-12-17T07:52:18Z | [pull_request 50004590301](https://github.com/solomonsealed/icechunk-go/actions/runs/50004590301), [push 50004586872](https://github.com/solomonsealed/icechunk-go/actions/runs/50004586872) | 19.6 | – | missing |
| solomonsealed/icechunk-go | before | [#59](https://github.com/solomonsealed/icechunk-go/pull/59) | main | `877f4694` | 2026-12-17T07:52:24Z | [pull_request 50004604870](https://github.com/solomonsealed/icechunk-go/actions/runs/50004604870), [push 50004598954](https://github.com/solomonsealed/icechunk-go/actions/runs/50004598954) | 20.6 | 72.8 | ok |
| solomonsealed/icechunk-go | before | [#60](https://github.com/solomonsealed/icechunk-go/pull/60) | main | `9902dd5a` | 2026-12-17T16:35:54Z | [pull_request 50102940210](https://github.com/solomonsealed/icechunk-go/actions/runs/50102940210), [push 50102836819](https://github.com/solomonsealed/icechunk-go/actions/runs/50102836819) | 6.7 | – | missing |
| solomonsealed/icechunk-go | before | [#61](https://github.com/solomonsealed/icechunk-go/pull/61) | main | `33a5db01` | 2026-12-17T16:39:40Z | [pull_request 50103737868](https://github.com/solomonsealed/icechunk-go/actions/runs/50103737868), [push 50103641097](https://github.com/solomonsealed/icechunk-go/actions/runs/50103641097) | 8.2 | 50.8 | ok |
| solomonsealed/icechunk-go | before | [#62](https://github.com/solomonsealed/icechunk-go/pull/62) | main | `9c065be1` | 2026-12-17T20:03:00Z | [pull_request 50145311820](https://github.com/solomonsealed/icechunk-go/actions/runs/50145311820), [push 50145303793](https://github.com/solomonsealed/icechunk-go/actions/runs/50145303793) | 5.1 | 72.0 | ok |
| solomonsealed/icechunk-go | before | [#63](https://github.com/solomonsealed/icechunk-go/pull/63) | main | `2c11794f` | 2026-12-17T20:03:04Z | [pull_request 50145327788](https://github.com/solomonsealed/icechunk-go/actions/runs/50145327788), [push 50145320347](https://github.com/solomonsealed/icechunk-go/actions/runs/50145320347) | 6.0 | 70.5 | ok |
| solomonsealed/icechunk-go | before | [#64](https://github.com/solomonsealed/icechunk-go/pull/64) | main | `4a81db50` | 2026-12-17T20:03:10Z | [pull_request 50145347725](https://github.com/solomonsealed/icechunk-go/actions/runs/50145347725), [push 50145338604](https://github.com/solomonsealed/icechunk-go/actions/runs/50145338604) | 6.3 | 45.6 | ok |
| solomonsealed/icechunk-go | before | [#65](https://github.com/solomonsealed/icechunk-go/pull/65) | main | `2449bce5` | 2026-12-17T20:10:28Z | [pull_request 50146795680](https://github.com/solomonsealed/icechunk-go/actions/runs/50146795680), [push 50146786072](https://github.com/solomonsealed/icechunk-go/actions/runs/50146786072) | 9.6 | – | missing |
| solomonsealed/icechunk-go | before | [#66](https://github.com/solomonsealed/icechunk-go/pull/66) | main | `50e07f04` | 2026-12-17T20:28:05Z | [pull_request 50150250156](https://github.com/solomonsealed/icechunk-go/actions/runs/50150250156), [push 50150239422](https://github.com/solomonsealed/icechunk-go/actions/runs/50150239422) | 6.3 | – | missing |
| solomonsealed/icechunk-go | after | [#65](https://github.com/solomonsealed/icechunk-go/pull/65) | main | `70b88f87` | 2026-12-17T20:44:44Z | [pull_request 50153473704](https://github.com/solomonsealed/icechunk-go/actions/runs/50153473704) | 6.7 | 52.8 | ok |
| solomonsealed/icechunk-go | after | [#68](https://github.com/solomonsealed/icechunk-go/pull/68) | main | `6405a851` | 2026-12-17T21:43:42Z | [pull_request 50164801498](https://github.com/solomonsealed/icechunk-go/actions/runs/50164801498) | 6.0 | – | pending |

### Cancelled jobs after the change

- solomonsealed/geozarr-go push `main` `5d33a252` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50000926888): `consistency` cancelled after waiting 121.4 min, for want of a runner.
- solomonsealed/geozarr-go pull_request PR #39 `issue-18-average-copy` `b7b41268` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50101157048): `test (ubuntu-latest)` cancelled after it started, by a newer run in concurrency group `ci-39`, this PR's group.
- solomonsealed/geozarr-go pull_request PR #39 `issue-18-average-copy` `b7b41268` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50101157048): `consistency` cancelled after waiting 1.2 min, by a newer run in concurrency group `ci-39`, this PR's group.
- solomonsealed/geozarr-go push `main` `d1837a52` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105055645): `consistency` cancelled after waiting 161.4 min, for want of a runner.
- solomonsealed/geozarr-go pull_request PR #43 `issue-20-reopen-written` `3f2b5696` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105119189): `consistency` cancelled after waiting 130.8 min, for want of a runner.
- solomonsealed/geozarr-go push `main` `87d73740` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105309753): `consistency` cancelled after waiting 160.7 min, for want of a runner.
- solomonsealed/geozarr-go push `main` `ca1cbb0f` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105387619): `consistency` cancelled after waiting 164.8 min, for want of a runner.
- solomonsealed/geozarr-go push `main` `2f1bff9c` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105453423): `consistency` cancelled after waiting 165.0 min, for want of a runner.
- solomonsealed/geozarr-go push `main` `3884c9a2` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50105634160): `consistency` cancelled after waiting 164.5 min, for want of a runner.
- solomonsealed/geozarr-go pull_request PR #45 `issue-4-stable-recordings` `4dfa7182` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50147640559): `consistency` cancelled after waiting 12.2 min, by a newer run in concurrency group `ci-45`, this PR's group.
- solomonsealed/geozarr-go pull_request PR #45 `issue-4-stable-recordings` `370fdc6d` [run](https://github.com/solomonsealed/geozarr-go/actions/runs/50150026496): `consistency` cancelled after waiting 6.5 min, by a newer run in concurrency group `ci-45`, this PR's group.

### Branch push runs after the change

None.

### Events after the change

| Repo | Event | Runs | Job names | Jobs never started (superseded / no runner / other) |
|---|---|---|---|---|
| solomonsealed/geozarr-go | pull_request | 18 | consistency, test (ubuntu-latest) | 3 / 1 / 0 |
| solomonsealed/geozarr-go | push `main` | 19 | consistency, test (ubuntu-latest) | 0 / 6 / 0 |
| solomonsealed/icechunk-go | pull_request | 2 | gcsstore, icechunk-python, test (macos-latest), test (ubuntu-latest) | 0 / 0 / 0 |
| solomonsealed/icechunk-go | push `main` | 4 | gcsstore, icechunk-python, test (macos-latest), test (ubuntu-latest) | 0 / 0 / 0 |
