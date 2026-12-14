package main

// The coverage instrumentor inserts calls into this package. Importing it
// here keeps it in the vendor directory, which -mod=vendor builds need.
import _ "github.com/antithesishq/antithesis-sdk-go/instrumentation"
