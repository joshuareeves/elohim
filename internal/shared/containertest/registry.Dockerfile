# An image registry for integration tests (package containertest). It's a
# Dockerfile so that what is pulled stays in Docker's build cache and no image
# is left behind.
FROM registry:3.1.5@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586
