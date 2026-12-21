// Command release-check is a main that imports the fault-injection module,
// which task release-check-test shows that task release-check refuses (spec
// m1/module-sdk, AC 14). Its folder's name starts with ".", so the go tool
// leaves it out of ./... and nothing else builds it.
package main

import _ "elohim/sdk/conformance/faultinjection" // what release-check must find

func main() {}
