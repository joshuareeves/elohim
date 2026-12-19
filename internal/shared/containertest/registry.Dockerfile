# An image registry for integration tests (package containertest). It's a
# Dockerfile so that what is pulled stays in Docker's build cache and no image
# is left behind.
FROM registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a
