// classify prints models.ClassifyBlock for "code|body" lines on stdin.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func main() {
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		code, body, _ := strings.Cut(sc.Text(), "|")
		c, _ := strconv.Atoi(code)
		b, t := models.ClassifyBlock(c, body)
		fmt.Fprintf(w, "%d\t%v\t%q\t%s\n", c, b, t, body)
	}
}
