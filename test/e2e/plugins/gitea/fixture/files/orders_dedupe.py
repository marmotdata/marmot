"""Loads the day's orders into the warehouse."""

import csv
import sys


def load(path):
    with open(path, newline="") as f:
        rows = list(csv.DictReader(f))
    return list({r["order_id"]: r for r in rows}.values())


if __name__ == "__main__":
    rows = load(sys.argv[1])
    print(len(rows))
