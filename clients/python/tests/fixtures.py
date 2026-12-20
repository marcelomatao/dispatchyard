"""The shared client fixtures, read from the repository's testdata/clients
(never copied): the file every Dispatchyard client must agree on."""

import json
import pathlib

PATH = pathlib.Path(__file__).resolve().parents[1] / "../../testdata/clients/answers.json"


def load() -> dict:
    with open(PATH, encoding="utf-8") as f:
        data = json.load(f)
    for name in ("cases", "raised_cases", "key_cases"):
        if not data.get(name):
            raise AssertionError(f"the fixtures file has no {name}")
    return data
