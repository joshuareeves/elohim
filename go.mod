module elohim

go 1.27

// npm packages sometimes ship Go files; keep them out of ./... patterns.
ignore ./web/node_modules
