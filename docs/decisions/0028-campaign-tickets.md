# 0028 — Campaign tickets are independent of the issue tracker

Accepted by the owner on 2026-12-03. This amends the campaign work boundary
in [decision 0022](0022-kernel-boundary-and-swarm-view.md).

A campaign needs to say who has the next move, what they should deliver,
and what would count as completion. Give each piece of that work a short
campaign-local ticket. Use the existing assignment ledger, member identities,
delivery receipts and destination rules. A ticket can be created, handed off
and closed in a campaign with no tracker installed.

The campaign's active queue ends at closure. Keep final dispositions and
authorized historical evidence for the brief and later inspection. For
unfinished work the holder records where it continues or why it was dropped.
A delivery receipt alone does not establish that the acceptance check passed.

A larger issue may span tickets and campaigns. The documentarian can update
that issue with selected progress through an authorized tracker client. The
tracker owns the external issue and its history. Tracker-specific credentials,
polling, synchronization, session launch and automatic reassignment stay
outside the kernel. The existing Plane project projection remains available.

We considered making a tracker issue mandatory for every assignment. That
would make external configuration a prerequisite for ad hoc work and burden
the longer-lived issue history with intermediate agent tasks. Revisit this
boundary if a campaign cannot hand off or verify work with the ledger, or if
a tracker publication needs new authority.

See [campaign tickets](../guides/campaign-tickets.md).
