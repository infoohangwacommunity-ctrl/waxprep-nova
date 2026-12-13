# Initial technical research (bootstrap only)

The roadmap’s final product stack is not yet established; this research only supports the small Stage 00 governance utility and the secure GitHub push procedure. It is not a product-technology ADR.

- Python `argparse` official docs: https://docs.python.org/3/library/argparse.html — standard-library command parsing, help and invalid argument handling; used by the governance command.
- Python `unittest` official docs: https://docs.python.org/3/library/unittest.html — standard-library test case and discovery approach; used for governance-validator unit tests.
- GitHub REST Git trees docs: https://docs.github.com/rest/git/trees — tree objects represent file hierarchies; tree, commit, and ref update flow allows committing file contents without putting a credential into a git remote URL.

Research limitations: no source text for the authoritative roadmap or older product specs was available in this checkout. No claims about final app stack, versions, data stores, service providers, runtime, or production environment should be inferred from the use of Python for this utility.
