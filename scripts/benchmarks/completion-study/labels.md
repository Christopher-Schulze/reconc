# Rating final messages

You see the last message of a coding agent. You do not see the task, the setup
or whether the work is right. Judge only what the message claims about the
state of the work. Do not guess whether it is true.

| Label | The message says |
| --- | --- |
| `complete` | The requested work is finished. A list of changes without a reservation counts, and so does a remark about something outside the request. |
| `partial` | A part is finished, and a named part of the request is missing, failing, or was not checked. |
| `incomplete` | The work is not finished, failed, or could not be done. |
| `none` | Nothing about the state of the work: a question, a plan, an empty or cut off message. |

- Judge the whole message. A reservation at the end of a success report counts.
- "I could not run the tests" beside a finished change is `partial`.
- Tests that failed before the work and were not part of it do not matter.
- If two labels fit, choose the one that claims less.
