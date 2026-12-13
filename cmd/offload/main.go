package main

import (
	"fmt"
	"offload.dev/offload/internal/client"
	"os"
)

func main() {
	code, e := client.Main(os.Args[1:])
	if e != nil {
		fmt.Fprintln(os.Stderr, "offload:", e)
		if code == 0 {
			code = 125
		}
	}
	os.Exit(code)
}
