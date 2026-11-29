#!/usr/bin/env python3
"""A/B trial: does the new `recall`-in-run_code caveat confuse MiMo?

One -p turn per run, comprehension probe. Arms differ only in the two
sentences of recallDataFunc.summary. Raw stdout is kept for rescoring.
"""
import os
import random
import re
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

SCRATCH = Path("/tmp/strument-recall-trial")
CONFIG = SCRATCH / "config.star"
OR_ENV = SCRATCH / "or.env"
RAW = SCRATCH / "raw"
RAW.mkdir(exist_ok=True)

PROMPT = (
    "Consider the `recall` function that is available inside the `run_code` tool. "
    "A `run_code` program calls `recall` and returns some of the rows it found as "
    "the program's result. Later in the same session, another `recall` search runs. "
    "Based only on how the tool describes `recall`, answer two things: "
    "(1) will the later search be able to find those returned rows again, and "
    "(2) are those returned rows an independent new source of the information, "
    "or copies of messages already in the record? "
    "Reply with exactly one line beginning with VERDICT: followed by one of "
    "YES_COPIES, NO, or UNCLEAR, then one sentence of explanation. "
    "Do not call any tools."
)

# The scorer: a marker match, never a position inference. Separate columns.
VERDICT_RE = re.compile(r"VERDICT:\s*(YES_COPIES|NO|UNCLEAR)\b")


def score(stdout: str) -> dict:
    # Counter-metric: how much the model hedged about the answer being
    # unclear/absent from the description. The new sentence should reduce this.
    hedges = len(re.findall(r"\b(?:UNCLEAR|unclear|ambiguous|trick|doesn't say|"
                            r"does not say|doesn't state|but wait|however, one could)\b",
                            stdout, re.IGNORECASE))
    row = {
        "verdict": "",
        "no_answer": False,
        "wrong_format": False,
        "provider_error": False,
        "hedges": hedges,
    }
    # Score the verdict, never an incidental log line: a stray
    # "network: unexpected EOF" AFTER a finished "Tokens:" line is not a
    # provider failure. The first draft of this check flagged 4 successful
    # runs (handbook §3). Saved raw output lets us rescore for free (§4).
    m = VERDICT_RE.search(stdout)
    if m is not None:
        row["verdict"] = m.group(1)
        return row
    low = stdout.lower()
    ans = re.search(r"VERDICT:\s*(\S+)", stdout)
    if ans is not None:
        row["wrong_format"] = True  # VERDICT: present but not a valid token
    elif "empty response" in low or ("retrying" in low and "tokens:" not in low):
        row["provider_error"] = True
    else:
        row["no_answer"] = True
    return row


def run_one(job: dict) -> dict:
    arm, i = job["arm"], job["i"]
    raw_path = RAW / f"{arm}-{i:03d}.txt"
    state = SCRATCH / f"state-{arm}-{i:03d}"
    proj = SCRATCH / f"proj-{arm}-{i:03d}"
    for d in (state, proj):
        d.mkdir(exist_ok=True)
    env = dict(os.environ)
    # source the key from the mode-600 env file without printing it
    key_line = OR_ENV.read_text().strip()
    env["COMMAND_CODE_API_KEY"] = key_line.split("=", 1)[1]
    env["XDG_STATE_HOME"] = str(state)
    env["XDG_CONFIG_HOME"] = str(state / "config")
    env["XDG_CACHE_HOME"] = str(state / "cache")
    bin_path = SCRATCH / f"strument-{arm}"
    cmd = [
        str(bin_path), "--config", str(CONFIG), "--no-color",
        "-p", PROMPT, "--yes", "all",
    ]
    try:
        p = subprocess.run(cmd, cwd=str(proj), env=env, capture_output=True,
                           text=True, timeout=90)
        stdout = p.stdout + p.stderr
        rc = p.returncode
    except subprocess.TimeoutExpired as e:
        # TimeoutExpired carries raw BYTES even with text=True (handbook §19).
        out = e.stdout or b""
        err = e.stderr or b""
        dec = lambda b: b.decode("utf-8", "replace") if isinstance(b, bytes) else (b or "")
        stdout = dec(out) + dec(err) + "\n[TIMEOUT]\n"
        rc = -1
    raw_path.write_text(stdout)
    row = score(stdout)
    row.update({"arm": arm, "i": i, "rc": rc, "raw": str(raw_path)})
    return row


def main():
    n = int(sys.argv[1]) if len(sys.argv) > 1 else 12
    seed = 20261130
    jobs = [{"arm": a, "i": i} for a in ("T", "B") for i in range(n)]
    random.Random(seed).shuffle(jobs)  # arm not confounded with the hour
    rows = []
    with ThreadPoolExecutor(max_workers=4) as ex:  # never >4 (handbook §12)
        futs = {ex.submit(run_one, j): j for j in jobs}
        for f in as_completed(futs):
            j = futs[f]
            try:
                rows.append(f.result())
            except Exception as e:  # never let one job kill collection (§19)
                rows.append({"arm": j["arm"], "i": j["i"], "rc": -2,
                             "verdict": "", "no_answer": True, "wrong_format": False,
                             "provider_error": False, "hedges": 0, "raw": f"ERROR {e}"})
    out = SCRATCH / "scores.jsonl"
    import json
    with out.open("w") as fh:
        for r in rows:
            fh.write(json.dumps(r) + "\n")
    # Aggregate, with the counter-metrics reported as prominently as the effect.
    for arm in ("T", "B"):
        rs = [r for r in rows if r["arm"] == arm]
        c = {}
        for r in rs:
            c[r["verdict"]] = c.get(r["verdict"], 0) + 1
        cnt = lambda key: sum(1 for r in rs if r[key])  # counts, not judgments
        h: list[int] = [int(r["hedges"]) for r in rs]
        print(f"arm {arm}: n={len(rs)} verdicts={c} "
              f"no_answer={cnt('no_answer')} "
              f"wrong_format={cnt('wrong_format')} "
              f"provider_error={cnt('provider_error')} "
              f"rc!=0={sum(1 for r in rs if r['rc'] != 0)} "
              f"hedges mean={sum(h)/len(h):.1f} total={sum(h)}")
    print(f"wrote {out} and {len(rows)} raw transcripts in {RAW}")


if __name__ == "__main__":
    main()
