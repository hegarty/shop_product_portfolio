// Command hashpw prints a bcrypt hash for an operator password, for the
// operators secret. It reads the password from stdin so it never appears
// in shell history or a process list:
//
//	go run ./cmd/hashpw < /dev/tty
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
)

func main() {
	fmt.Fprint(os.Stderr, "password (input is read from stdin): ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "hashpw:", err)
		os.Exit(1)
	}
	h, err := auth.HashPassword(strings.TrimRight(line, "\r\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hashpw:", err)
		os.Exit(1)
	}
	fmt.Println(h)
}
