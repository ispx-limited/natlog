# Architecture

natlog is one binary between the CGNAT devices and the store. Devices send
the syslog they already send; natlog turns any vendor's lines into one
event model, stores the events in ClickHouse and answers lookups from
them.

![CGNAT devices send syslog to natlog, which inserts into ClickHouse and answers audited lookups for abuse desks and legal teams](../assets/images/where-natlog-sits.png)

The red path is the one that returns personal data. Every request on it
needs a bearer token and writes a row to the audit table with the
principal that asked. RADIUS accounting and NetFlow are the next inputs;
they produce the same events and change nothing downstream.

## Inside the binary

![The pipeline from listener through header parsing and grammars to a queue, a fan-out and three outputs, with the ClickHouse output opened up below](../assets/images/inside-the-binary.png)

Nothing between the socket and the queue waits on anything. A listener
reads UDP and TCP, the header parser splits the syslog envelope from the
text, and the grammars run on the receiving goroutine, since a line costs
under a microsecond to parse and a hand-off to a worker pool would cost
more. The queue never blocks an input: when it is full the event is
dropped and counted.

The only slow party is the store, and it is kept behind a channel and a
disk spool. The ClickHouse output encodes events into RowBinary as they
arrive and hands a batch to a sender goroutine when it reaches
`batch_rows` or `flush_interval`. The sender has two batches in flight;
a third arriving while both are busy goes to the spool, as does any batch
the store cannot take. A replayer drains the spool oldest first every five
seconds while inserts succeed. A batch ClickHouse rejects outright is
dropped and counted, because replaying it would fail the same way.

## What happens when the store goes away

![Timeline of the live test: two million lines received, ClickHouse paused during the second million, spool files growing to 342 and draining to zero, two million rows stored with nothing dropped](../assets/images/store-outage.png)

Measured on a development machine with a million NFWare session lines
sent twice over TCP. The spool took batches twice: during the first burst
because the sender had two in flight, and for the whole of the pause.
Both drained to zero. Two million rows stored, nothing dropped, nothing
logged as an error.
