# B9 review of `89d05f4`

**ACCEPTED.** The session cap remains HTTP 429 and now returns `too_many_sessions`. The existing regression asserts the code and verifies both pre-existing sessions remain usable. Reviewed by inspection. [Route](../../../internal/httpapi/chat_caller.go#L407-L412) · [Test](../../../internal/httpapi/chat_review3_test.go#L248-L272)
