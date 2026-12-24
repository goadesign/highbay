module example.com/highbay-fixture-test-dependencies

go 1.24

// go mod tidy for legacy Goa fixtures loads faker's and yaml.v3's tests.
require (
	github.com/manveru/gobdd v0.0.0-20131210092515-f1a17fdd710b
	gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405
)
