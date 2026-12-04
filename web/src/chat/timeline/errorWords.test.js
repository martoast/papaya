import { test } from 'node:test'
import assert from 'node:assert/strict'
import { errorWords } from './errorWords.js'

test('a failure in words, whatever shape it came in', () => {
  assert.equal(errorWords('<tool_use_error>File does not exist.</tool_use_error>'), 'File does not exist.')
  assert.equal(errorWords('{"error":{"type":"invalid_request_error","message":"model not found"}}'), 'Model not found')
  assert.equal(errorWords('API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}'), 'Prompt is too long')
  assert.equal(errorWords('{"message":"rate limited, retry in 30s"}'), 'Rate limited, retry in 30s')
  assert.equal(errorWords('{"error":"permission denied"}'), 'Permission denied')
  assert.equal(errorWords('{"errors":[{"message":"invalid token"}]}'), 'Invalid token')
  assert.equal(errorWords('MCP error -32603: {"detail":"upstream timed out"}'), 'MCP error -32603: upstream timed out')
  assert.equal(errorWords('Error: ENOENT: no such file or directory\n    at Object.openSync (fs.js:1)'), 'ENOENT: no such file or directory')
  assert.equal(errorWords({ error: { message: 'boom' } }), 'Boom')
  assert.equal(errorWords(''), '')
  assert.equal(errorWords(null), '')
  assert.equal(errorWords('{"ok":false}'), '')
  const long = errorWords('x'.repeat(400))
  assert.ok(long.length <= 160 && long.endsWith('…'))
})
