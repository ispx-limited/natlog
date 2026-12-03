---
hide:
  - toc
---

<section class="ispx-home" markdown>
<div class="ispx-home__copy" markdown>

<h1 class="ispx-sr-only">natlog</h1>

<p class="ispx-kicker">Carrier-grade NAT translation logs from any vendor, stored in ClickHouse, answering which subscriber held a public address and port at a time.</p>

<div class="ispx-actions" markdown>
[Get started](guides/quickstart.md){ .ispx-btn .ispx-btn--primary }
[View on GitHub](https://github.com/ispx-limited/natlog){ .ispx-btn .ispx-btn--ghost }
</div>

<div class="ispx-signal__chips">
  <span class="ispx-chip">One binary</span>
  <span class="ispx-chip">Vendors as YAML</span>
  <span class="ispx-chip">Audited lookups</span>
</div>

</div>
</section>

## Built for the question a CGNAT log has to answer

<div class="ispx-card-grid" markdown>

<div class="ispx-card" markdown>
### Any vendor, one event model
A grammar file turns NFWare, A10, Juniper, F5, 6WIND or MikroTik lines into session, port, port block and address events. Add a vendor by adding a file.
</div>

<div class="ispx-card" markdown>
### Stored for the lookup
ClickHouse, ordered by translated address, port and time, with codecs chosen by measurement and a retention that is a setting. A spool on disk carries a burst through a store outage.
</div>

<div class="ispx-card" markdown>
### Answers you can hand to a court
Who held this address and port at this time, with when the mapping opened and closed. Every lookup needs a token and is written to an audit table with who asked.
</div>

</div>

## How it fits together

![CGNAT devices send syslog to natlog, which inserts into ClickHouse and answers audited lookups](assets/images/where-natlog-sits.png)

One binary, one store, one API. The [architecture](guides/architecture.md) page opens the binary up.
