"""Loads the day's orders into the warehouse."""

import csv
import sys


def load(path):
    with open(path, newline="") as f:
        return list(csv.DictReader(f))


if __name__ == "__main__":
    rows = load(sys.argv[1])
    print(len(rows))
