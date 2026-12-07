package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/levapveeskela/lv24-brain/eval"
)

// printEvalCorpusReport prints a corpus run: the metrics, the run facts, one
// line per task, the hybrid column and the parity verdict. It prints numbers
// and record ids only, never a record title, snippet or body.
func printEvalCorpusReport(w io.Writer, report eval.Report) {
	printEvalReport(w, "corpus", report)
	if report.Run != nil {
		fmt.Fprintf(w, "\nrun: %d records indexed in %.0f ms", report.Run.RecordsIndexed, report.Run.IndexBuildMS)
		if report.Hybrid != nil {
			fmt.Fprintf(w, ", embedded in %.0f ms", report.Run.EmbedMS)
		}
		fmt.Fprintf(w, ", %d tasks run\n", report.Run.TasksRun)
		fmt.Fprintf(w, "scope: indexed %s; not indexed %s (term statistics differ from the live index)\n",
			strings.Join(report.Run.IndexedKinds, ", "), strings.Join(report.Run.ExcludedKinds, ", "))
	}
	printEvalCorpusTasks(w, report)
	if report.Hybrid != nil {
		printEvalHybrid(w, report)
	}
	if report.Parity != nil {
		printEvalParity(w, *report.Parity)
	}
}

// printEvalCorpusTasks prints the rank of the first expected id per task, and
// the hybrid rank when there is a hybrid column.
func printEvalCorpusTasks(w io.Writer, report eval.Report) {
	if len(report.Tasks) == 0 {
		return
	}
	fmt.Fprintln(w)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	header := "task\trank\tresult"
	if report.Hybrid != nil {
		header += "\thybrid rank\thybrid result"
	}
	fmt.Fprintln(table, header)
	for index, task := range report.Tasks {
		row := fmt.Sprintf("%s\t%s\t%s", task.ID, evalRank(task), evalOutcome(task))
		if report.Hybrid != nil && index < len(report.Hybrid.Tasks) {
			hybrid := report.Hybrid.Tasks[index]
			row += fmt.Sprintf("\t%s\t%s", evalRank(hybrid), evalOutcome(hybrid))
		}
		fmt.Fprintln(table, row)
	}
	_ = table.Flush()
}

func evalRank(task eval.TaskResult) string {
	if task.FirstExpectedRank == 0 {
		return "-"
	}
	return fmt.Sprint(task.FirstExpectedRank)
}

// evalOutcome is hit or miss, plus the leaked forbidden ids.
func evalOutcome(task eval.TaskResult) string {
	outcome := "miss"
	if task.FirstExpectedRank > 0 {
		outcome = "hit"
	}
	if len(task.Leaked) > 0 {
		outcome += " leaked " + strings.Join(task.Leaked, ",")
	}
	return outcome
}

// printEvalParity prints the stage M3 verdict per column.
func printEvalParity(w io.Writer, parity eval.Parity) {
	fmt.Fprintf(w, "\nparity: %d tasks with a reference answer, reference recall %.3f (rule: brain recall@%d >= reference - %.2f)\n",
		parity.Tasks, parity.ReferenceRecall, eval.K, parity.Tolerance)
	fmt.Fprintf(w, "  lexical  recall@%d %.3f  %s\n", eval.K, parity.Lexical.RecallAt5, parity.Lexical.Verdict)
	if parity.Hybrid != nil {
		fmt.Fprintf(w, "  hybrid   recall@%d %.3f  %s\n", eval.K, parity.Hybrid.RecallAt5, parity.Hybrid.Verdict)
	}
}

// endpointOrigin names the scheme and host of an endpoint without its path,
// credentials or query.
func endpointOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return "the configured endpoint"
	}
	return parsed.Scheme + "://" + parsed.Host
}
