# Baseline: go test ./... (exit 1) — 2026-11-26

Command: go test ./... (run via tests prover, exit status 1)

- Package tinyrepo: FAIL (0.007s)
- FAIL: TestSum — calc_test.go:7: "Sum(2, 3) = 6, want 5"
- PASS: TestSumZero

Root cause (from source read): calc.go:5 `return a * b` — Sum multiplies instead of adding.
Fix: `return a + b`. Tests themselves are correct and must not be modified.

Raw go test JSON output (verbatim from prover run):

{"Time":"2026-11-26T02:32:40.7243307+08:00","Action":"start","Package":"tinyrepo"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"run","Package":"tinyrepo","Test":"TestSum"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"output","Package":"tinyrepo","Test":"TestSum","Output":"=== RUN   TestSum\n"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"output","Package":"tinyrepo","Test":"TestSum","Output":"    calc_test.go:7: Sum(2, 3) = 6, want 5\n"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"output","Package":"tinyrepo","Test":"TestSum","Output":"--- FAIL: TestSum (0.00s)\n"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"fail","Package":"tinyrepo","Test":"TestSum","Elapsed":0}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"run","Package":"tinyrepo","Test":"TestSumZero"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"output","Package":"tinyrepo","Test":"TestSumZero","Output":"=== RUN   TestSumZero\n"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"output","Package":"tinyrepo","Test":"TestSumZero","Output":"--- PASS: TestSumZero (0.00s)\n"}
{"Time":"2026-11-26T02:32:40.7300596+08:00","Action":"pass","Package":"tinyrepo","Test":"TestSumZero","Elapsed":0}
{"Time":"2026-11-26T02:32:40.731085+08:00","Action":"output","Package":"tinyrepo","Output":"FAIL\n"}
{"Time":"2026-11-26T02:32:40.731085+08:00","Action":"output","Package":"tinyrepo","Output":"FAIL\ttinyrepo\t0.007s\n"}
{"Time":"2026-11-26T02:32:40.731085+08:00","Action":"fail","Package":"tinyrepo","Elapsed":0.007}
