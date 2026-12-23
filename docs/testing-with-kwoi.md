# Testing with KWOI

How to read KWOI results and how to fit KWOI into a test plan. Use cases, the KWOK comparison
and limitations are in the [README](../README.md#when-to-use-kwoi).

## What the results mean

**KWOI helps you find what breaks first. It does not prove that production will hold.**

- **Pods never run.** `Running` and `Healthy` are simulated status. No image is pulled and no process starts.
- **The hub is real.** Memory, queues and errors of the controller under test are real measurements.
- **Object count matters as much as cluster count.** 50 full clusters can be harder on a hub than 1,000 empty ones.
- **Latency is optimistic.** An in-memory API can answer faster than a real cluster.

## Recommended test workflow

1. Run the controller under test in a real cluster, for example kind.
2. Run the same test against about 20 KWOK clusters and 20 KWOI clusters.
3. Compare memory, reconcile time and API calls on the hub.
4. If the numbers match closely, scale KWOI up until something breaks.
5. Confirm the bottleneck on a few real clusters.

Run KWOI on a separate machine or set resource limits, so it does not compete with the hub for CPU and memory.
