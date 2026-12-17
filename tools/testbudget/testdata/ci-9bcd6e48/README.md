# Recorded CI runs

These gzip files contain the timing and verdict events from the `test.json`
artifacts from
[CI run 47738318604](https://github.com/promptctl/links-issue-tracker/actions/runs/47738318604)
at commit `9bcd6e48a798d914b00dce87b16a9eb517815b37`.

- `epyc-7763.json.gz` is attempt 1, artifact 16025187395.
- `epyc-9v45.json.gz` is attempt 2, artifact 16026356591.

The extraction removed events whose Action is `output` and kept every
other event unchanged. The CPU models appear in the Runner CPU step of each
attempt. The first attempt's tests passed and its existing runtime budget
failed.
