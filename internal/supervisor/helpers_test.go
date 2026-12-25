package supervisor_test

import "strconv"

func itoa(n int) string { return strconv.Itoa(n) }

// atoi returns 0 for what is not a number.
func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
