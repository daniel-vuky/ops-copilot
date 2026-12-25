// Package claudecli is the cli adapter of the investigations.Investigator
// port: it plays an attempt with the pinned Claude CLI (ADR 0029).
//
// The stream reader (stream.go) turns the lines of the CLI's stream-json
// output into turn reports, an outcome and typed errors (ADR 0029 decision
// 5). It knows no process, clock or file. The blocks of an answer are the
// assistant events of its message id that carry no error; content_block_*
// events are not read. A streamed message that reaches message_stop with no
// such event is no answer: it gives no Turn, its usage is dropped, and its
// tokens come with the correction of the final Turn. A broken answer that
// has a block is an answer like any other, with the usage of its
// message_start. A run that fails keeps the usage of its answers: one that is
// complete and still waits to be known as final or not is then reported once,
// as not final, when the stream ends; a streamed answer without its
// message_stop is not complete and stays unreported. An event of a sub-agent,
// one whose parent_tool_use_id is not null, ends the run with an error a
// retry may help; it is not a broken lock. During a run the adapter returns
// an *investigations.CheckError for a broken lock only: a CLI that cannot
// start is a plain error of fixed text there.
package claudecli
