---
worth: yes
where: tools/release-bundle.sh:24
added: 2026-12-13
---

# Release dry run breaks with an exported CDPATH

When `CDPATH=.` is exported, a relative `RELEASE_DIR` can resolve to a two-line path. w-ci reproduced this with the existing directory resolution in a scratch directory. Use an absolute path, or clear `CDPATH` in the script. Hosted releases pass an absolute output directory and are not affected.
