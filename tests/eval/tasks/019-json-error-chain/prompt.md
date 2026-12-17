`load` in `load.py` should raise `ValueError` when the text is not valid
JSON. The error must keep the original `json.JSONDecodeError` as its
cause (`__cause__`). The wrapper's message must include the decoder's message
text, `line N` and `column M`; the character offset is optional. Valid JSON
returns the parsed value.

The failing test shows the current behaviour.
