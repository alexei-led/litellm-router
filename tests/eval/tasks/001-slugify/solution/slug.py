import re


def slugify(text: str) -> str:
    parts = re.split(r"[^a-z0-9]+", text.lower())
    return "-".join(p for p in parts if p)
