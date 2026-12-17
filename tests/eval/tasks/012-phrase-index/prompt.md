Implement `build_index` and `search` in `search_index.py`.

`build_index(docs)` receives `{doc_id: text}` and returns any value that
`search` accepts as its index. You choose the shape.

Tokenize text into maximal runs of ASCII letters and digits, lowercased.
Every other character separates tokens.

`search(index, phrase)` tokenizes `phrase` the same way and returns the sorted
list of doc ids where those tokens appear consecutively and in order. An empty
phrase returns `[]`. For a phrase with several tokens, punctuation between the
words in the document does not break adjacency: adjacency is about token
positions, not characters.
