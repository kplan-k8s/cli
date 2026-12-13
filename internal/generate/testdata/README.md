Golden files of the generator: copies of `examples/platform/handlers.k` and `examples/crs/crs.k`
of the kplan repository, where `make manifests-check` verifies them against the handler
manifests. Tests compare the generated files with them, ignoring the leading comment block.
Update the copies when the format changes in kplan.
