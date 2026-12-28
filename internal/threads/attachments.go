package threads

// Attachments of a message (docs/chat/04-chat-ui.md section 4.5,
// docs/chat/12-review-resolutions.md R5).
//
// A message.send names attachments the caller uploaded to the thread
// earlier. The send decides them with the message: each must be the
// caller's, of this thread, and not claimed by another message (a resend of
// the same command may claim it again); the batch that stores the message
// claims them (store.Batch.Attachments), so an upload is either swept or
// referred to, never both. The user item lists them (agent.AttachmentRef).
//
// Images go to the agent inline, as base64 image blocks in the user line.
// The line stored in the outbox holds a placeholder where the bytes go
// (agent.InlinePlaceholder) and names that spot with a redact pointer: the
// sender puts the bytes in at the moment of the write, so neither the hub's
// stored row nor the runner's log holds them. The sender reads the stored
// bytes and checks them against the size and sha256 recorded at upload
// before it asks the dispatch gate; the gate is then held only through
// Conn.Write of the finished line (bounded by agent.MaxInlineEncodedSize),
// as for any row.
//
// Files (anything that is not an image) are not carried to the machine yet:
// placing them there is deferred (docs/chat/progress/attachments.md), the
// upload refuses them and a send naming one is refused.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Attachments gives the sender the hub's stored attachment bytes.
// internal/chatwire builds it from the hub's attachments directory.
type Attachments interface {
	// Open opens the stored bytes of the attachment whose hub file is name
	// (agent.Attachment.Path).
	Open(name string) (io.ReadCloser, error)
}

// reasonAttachPrefix starts the reason a turn is recorded undeliverable
// with when its attachments could not be carried (refuseDispatch).
const reasonAttachPrefix = "an attachment could not be delivered: "

// inlineRef is one image of a turn row: the placeholder in the row's line
// and the stored bytes that replace it.
type inlineRef struct {
	placeholder string
	prefix      string // Codex embeds the bytes in a data URL.
	file        string // hub file name
	size        int64
	sha256      string
}

// attachmentsOf decides the attachments of a message.send for the item
// itemID: the refs the item lists and the claims its batch makes. ack is
// the refusal, when there is one.
func (a *actor) attachmentsOf(c cmdMsg, itemID string) ([]agent.AttachmentRef, []store.AttachmentClaim, *agent.Ack) {
	cmd := c.cmd
	refuse := func(code, msg string) ([]agent.AttachmentRef, []store.AttachmentClaim, *agent.Ack) {
		ack := nack(cmd, code, msg)
		return nil, nil, &ack
	}
	if a.m.cfg.Attachments == nil {
		return refuse(CodeInvalid, "attachments are not available")
	}
	var refs []agent.AttachmentRef
	var claims []store.AttachmentClaim
	var inline int64
	for _, id := range cmd.Attachments {
		at, err := a.store().GetAttachment(a.ctx, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (at.ThreadID != a.id || at.Owner != c.caller.Login)) {
			// Another person's upload, or another thread's, answers exactly
			// as a missing one.
			return refuse(CodeNotFound, fmt.Sprintf("no such attachment %q; attach it again", id))
		}
		if err != nil {
			return refuse(CodeBusy, "could not read the attachment: "+err.Error())
		}
		if at.MessageID != "" && at.ClientID != cmd.ClientID {
			return refuse(CodeConflict, fmt.Sprintf("%q was already sent with another message; attach it again", at.Name))
		}
		ref := at.AttachmentRef
		claim := store.AttachmentClaim{ID: at.ID, Owner: c.caller.Login, MessageID: itemID, ClientID: cmd.ClientID}
		switch at.Kind {
		case agent.AttachImage:
			if !slices.Contains(agent.ImageTypes, at.Mime) || at.Size <= 0 || at.Size > agent.MaxImageBytes {
				return refuse(CodeInvalid, fmt.Sprintf("%q cannot be sent as an image", at.Name))
			}
			ref.Inline = true
			inline += int64(base64.StdEncoding.EncodedLen(int(at.Size)))
		default:
			return refuse(CodeInvalid, fmt.Sprintf("%q is not an image: only images can be sent to the agent for now", at.Name))
		}
		refs = append(refs, ref)
		claims = append(claims, claim)
	}
	// The adapter checks the exact line when the message is written; this
	// is the same budget, decided before the message is accepted (12 R5),
	// with room for the text and the envelope.
	if inline+int64(len(cmd.Text))+64<<10 > agent.MaxInlineEncodedSize {
		return refuse(CodeInvalid, fmt.Sprintf("the images of this message come to %d bytes encoded; one message may carry %d. Send fewer or smaller images.",
			inline, agent.MaxInlineEncodedSize))
	}
	return refs, claims, nil
}

// attachTo lists refs on the user item itemID of the batch.
func (b *batch) attachTo(itemID string, refs []agent.AttachmentRef) error {
	it, err := b.getItem(itemID)
	if err != nil {
		return err
	}
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil {
		return fmt.Errorf("user item %s: %w", itemID, err)
	}
	um.Attachments = refs
	if it.Payload, err = marshal(um); err != nil {
		return err
	}
	b.putItem(it)
	return nil
}

// sentAttachments is what the adapter is given for the attachments of
// message msgID: images by placeholder.
func (a *actor) sentAttachments(msgID string, refs []agent.AttachmentRef) ([]agent.SentAttachment, error) {
	out := make([]agent.SentAttachment, 0, len(refs))
	for _, ref := range refs {
		at, err := a.store().GetAttachment(a.ctx, ref.ID)
		if err != nil || at.ThreadID != a.id {
			return nil, fmt.Errorf("the attachment %q is no longer on the hub", ref.Name)
		}
		if !ref.Inline || at.Kind != agent.AttachImage {
			return nil, fmt.Errorf("the attachment %q is not an image", ref.Name)
		}
		sa := agent.SentAttachment{AttachmentRef: ref}
		sa.Size, sa.Mime = at.Size, at.Mime
		sa.Placeholder = agent.InlinePlaceholder(msgID, at.ID)
		out = append(out, sa)
	}
	return out, nil
}

// rowAttachments is what the sender must do for a turn row besides writing
// it: the images to put into its line. problem, when set, says why the row
// can never be delivered.
func (a *actor) rowAttachments(row store.OutboxEntry) (inl []inlineRef, problem string, err error) {
	if row.Kind != kindTurn && row.Kind != kindSteer {
		return nil, "", nil
	}
	it, err := a.store().GetItem(a.ctx, userItemID(a.id, row.ID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read item of %s: %w", row.ID, err)
	}
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil || len(um.Attachments) == 0 {
		return nil, "", nil
	}
	for _, ref := range um.Attachments {
		at, err := a.store().GetAttachment(a.ctx, ref.ID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && at.ThreadID != a.id) {
			return nil, reasonAttachPrefix + fmt.Sprintf("%q is no longer on the hub", ref.Name), nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("read attachment %s: %w", ref.ID, err)
		}
		if !ref.Inline {
			return nil, reasonAttachPrefix + fmt.Sprintf("%q is not an image", ref.Name), nil
		}
		prefix := ""
		if a.thread.Agent == agent.KindCodex {
			if !slices.Contains(agent.ImageTypes, at.Mime) {
				return nil, reasonAttachPrefix + "unsupported image type", nil
			}
			prefix = "data:" + at.Mime + ";base64,"
		}
		inl = append(inl, inlineRef{prefix: prefix, placeholder: agent.InlinePlaceholder(msgOfItem(a.id, it.ID), at.ID), file: at.Path, size: at.Size, sha256: at.SHA256})
	}
	return inl, "", nil
}

// errAttachChanged: the stored bytes of an attachment are not the ones that
// were uploaded.
var errAttachChanged = errors.New("its stored bytes changed since the upload")

// inflate returns line with each image placeholder replaced by the base64
// of its stored bytes, checked against the size and hash recorded at
// upload. Each placeholder must occur exactly once, as a JSON string.
func inflate(line []byte, inl []inlineRef, att Attachments) ([]byte, error) {
	for _, in := range inl {
		data, err := readStored(att, in.file, in.size, in.sha256)
		if err != nil {
			return nil, err
		}
		quoted := []byte(`"` + in.prefix + in.placeholder + `"`)
		if bytes.Count(line, quoted) != 1 {
			return nil, fmt.Errorf("the line does not hold the image's place exactly once")
		}
		enc := make([]byte, 0, base64.StdEncoding.EncodedLen(len(data))+2+len(in.prefix))
		enc = append(enc, '"')
		enc = append(enc, in.prefix...)
		enc = base64.StdEncoding.AppendEncode(enc, data)
		enc = append(enc, '"')
		line = bytes.Replace(line, quoted, enc, 1)
	}
	return line, nil
}

// readStored reads a stored attachment whole (an image, at most
// agent.MaxImageBytes) and checks it.
func readStored(att Attachments, file string, size int64, sum string) ([]byte, error) {
	if size <= 0 || size > agent.MaxImageBytes {
		return nil, fmt.Errorf("an inline image of %d bytes", size)
	}
	r, err := att.Open(file)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(data)
	if int64(len(data)) != size || hex.EncodeToString(h[:]) != sum {
		return nil, errAttachChanged
	}
	return data, nil
}
