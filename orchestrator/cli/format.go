package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

func newTable(writer io.Writer, headers ...string) *tabwriter.Writer {
	table := tabwriter.NewWriter(writer, 0, 4, 3, ' ', 0)
	fmt.Fprintln(table, strings.Join(headers, "\t"))

	return table
}

func row(table *tabwriter.Writer, columns ...any) {
	parts := make([]string, len(columns))

	for index, column := range columns {
		parts[index] = fmt.Sprint(column)
	}

	fmt.Fprintln(table, strings.Join(parts, "\t"))
}

func age(timestamp time.Time) string {
	if timestamp.IsZero() {
		return "-"
	}

	elapsed := time.Since(timestamp)

	switch {
	case elapsed < 0:
		return "0s"
	case elapsed < time.Minute:
		return fmt.Sprintf("%ds", int(elapsed.Seconds()))
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm", int(elapsed.Minutes()))
	case elapsed < 48*time.Hour:
		return fmt.Sprintf("%dh", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd", int(elapsed.Hours()/24))
	}
}

func dash(value int) string {
	if value == 0 {
		return "-"
	}

	return fmt.Sprint(value)
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}

	return value
}
