import re

_WORD = re.compile(r"[A-Za-z0-9]+")


def _tokens(text):
    return [m.group(0).lower() for m in _WORD.finditer(text)]


def build_index(docs):
    index = {}
    for doc_id, text in docs.items():
        positions = {}
        for pos, token in enumerate(_tokens(text)):
            positions.setdefault(token, []).append(pos)
        index[doc_id] = positions
    return index


def search(index, phrase):
    wanted = _tokens(phrase)
    if not wanted:
        return []
    hits = []
    for doc_id, positions in index.items():
        for start in positions.get(wanted[0], []):
            if all((start + offset) in positions.get(token, [])
                   for offset, token in enumerate(wanted[1:], 1)):
                hits.append(doc_id)
                break
    return sorted(hits)
