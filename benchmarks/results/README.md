# Benchmark results

One JSON file per series, named `YYYY-MM-DD-<image>.json`: a list with the output of every `bench.py` run, plus its
`round`. Times are in seconds, memory and disk in MiB.
`YYYY-MM-DD-nginx-load.jsonl` is the output of `load.py`: one JSON object for each measurement, times in milliseconds.
[`../README.md`](../README.md) has the environment and the tables of the latest series.

To add a series, copy [`../TEMPLATE.md`](../TEMPLATE.md) next to the JSON file and complete it.
