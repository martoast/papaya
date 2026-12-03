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
// stored row nor the runner's log holds them. Other files are placed on the
// thread's machine, in its private attachments directory there
// (runner.SSHClient.AttachmentDir), and the line names each file's absolute
// path; the agent is launched with that directory added so it may read them.
//
// Placing files is part of writing the message, so it passes the dispatch
// gate with the message's stored authority: the sender asks the gate before
// it copies anything (a refusal places nothing), copies without holding the
// gate (a copy can take long, and a revocation must not wait for it), then
// asks again and holds it through the write as for any row. A message
// refused or withheld after its files were placed has them removed again,
// so a withdrawn message leaves no file on the machine.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Attachments carries the attachments of messages to their agents: the
// hub's stored bytes and the thread's machine. internal/chatwire builds it
// from the hub's attachments directory and the runner client.
type Attachments interface {
	// Open opens the stored bytes of the attachment whose hub file is name
	// (agent.Attachment.Path).
	Open(name string) (io.ReadCloser, error)
	// RemoteDir makes the thread's private attachments directory on its
	// machine and returns its absolute path. It reaches the machine.
	RemoteDir(ctx context.Context, t runner.Target, threadID string) (string, error)
	// Place writes size bytes from r to name in that directory: an
	// exclusive temporary file, mode 0600, renamed into place.
	Place(ctx context.Context, t runner.Target, threadID, name string, size int64, r io.Reader) error
	// Unplace removes name from that directory; a missing file is not an
	// error.
	Unplace(ctx context.Context, t runner.Target, threadID, name string) error
}

// reasonAttachPrefix starts the reason a turn is recorded undeliverable
// with when its attachments could not be carried (refuseDispatch).
const reasonAttachPrefix = "an attachment could not be delivered: "

// inlineRef is one image of a turn row: the placeholder in the row's line
// and the stored bytes that replace it.
type inlineRef struct {
	placeholder string
	file        string // hub file name
	size        int64
	sha256      string
}

// fileRef is one file of a turn row, to be placed on the machine.
type fileRef struct {
	name   string // on the machine, in the thread's attachments directory
	file   string // hub file name
	size   int64
	sha256 string
}

// sendPrep is what Manager.Do learned before handing a message.send with
// attachments to the actor: the thread's attachments directory on its
// machine (only when the message has files), which takes the network.
type sendPrep struct {
	remoteDir string
}

// prepareSend runs on the caller's goroutine, before the command reaches the
// actor, so the actor never waits on the network. A command that already has
// a receipt is answered from it by the actor: nothing is prepared.
func (m *Manager) prepareSend(ctx context.Context, caller agent.Caller, cmd agent.ClientCommand) (*sendPrep, *agent.Ack) {
	if m.cfg.Attachments == nil {
		ack := nack(cmd, CodeInvalid, "attachments are not available")
		return nil, &ack
	}
	if _, found, err := m.cfg.Store.GetReceipt(ctx, caller.Login, cmd.ClientID); err == nil && found {
		return &sendPrep{}, nil
	}
	t, err := m.cfg.Store.GetThread(ctx, cmd.ThreadID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !m.visible(caller, t)) {
		ack := notFound(cmd)
		return nil, &ack
	}
	if err != nil {
		ack := nack(cmd, CodeBusy, "could not read the thread: "+err.Error())
		return nil, &ack
	}
	files := false
	for _, id := range cmd.Attachments {
		a, err := m.cfg.Store.GetAttachment(ctx, id)
		if err != nil || a.ThreadID != t.ID || a.Owner != caller.Login {
			// Decided again by the actor, which answers it.
			continue
		}
		files = files || a.Kind != agent.AttachImage
	}
	if !files {
		return &sendPrep{}, nil
	}
	dir, err := m.cfg.Attachments.RemoteDir(ctx, runner.Target{Host: t.Machine, User: t.SSHUser}, t.ID)
	if err != nil {
		m.cfg.Logf("threads: thread %s: prepare the attachments directory: %v", t.ID, err)
		ack := nack(cmd, CodeBusy, "the machine could not be reached to prepare the attached files; retry")
		if errors.Is(err, runner.ErrUnsafeDestination) {
			ack = nack(cmd, CodeInvalid, "the attachments folder on the machine is not safe to write to: "+err.Error())
		}
		return nil, &ack
	}
	return &sendPrep{remoteDir: dir}, nil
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
	if c.prep == nil || a.m.cfg.Attachments == nil {
		return refuse(CodeInvalid, "attachments are not available")
	}
	var refs []agent.AttachmentRef
	var claims []store.AttachmentClaim
	var inline, files int64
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
			ref.Kind, ref.Inline = agent.AttachFile, false
			files += at.Size
			if c.prep.remoteDir == "" {
				return refuse(CodeBusy, "the attached files could not be prepared on the machine; retry")
			}
			claim.RemotePath = c.prep.remoteDir + "/" + attach.MachineName(at.ID, at.Name)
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
	if files > agent.MaxMessageFileBytes {
		return refuse(CodeInvalid, fmt.Sprintf("the files of this message come to %d bytes; one message may carry %d", files, agent.MaxMessageFileBytes))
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
// message msgID: images by placeholder, files by their path on the machine.
// claimed are the claims of the batch being built: a message started in the
// batch that sends it is not in the store yet.
func (a *actor) sentAttachments(msgID string, refs []agent.AttachmentRef, claimed []store.AttachmentClaim) ([]agent.SentAttachment, error) {
	out := make([]agent.SentAttachment, 0, len(refs))
	for _, ref := range refs {
		at, err := a.store().GetAttachment(a.ctx, ref.ID)
		if err != nil || at.ThreadID != a.id {
			return nil, fmt.Errorf("the attachment %q is no longer on the hub", ref.Name)
		}
		sa := agent.SentAttachment{AttachmentRef: ref}
		sa.Size, sa.Mime = at.Size, at.Mime
		if ref.Inline {
			sa.Placeholder = agent.InlinePlaceholder(msgID, at.ID)
		} else {
			remote := at.RemotePath
			if i := slices.IndexFunc(claimed, func(c store.AttachmentClaim) bool { return c.ID == at.ID }); i >= 0 {
				remote = claimed[i].RemotePath
			}
			if remote == "" {
				return nil, fmt.Errorf("the attachment %q has no place on the machine", ref.Name)
			}
			sa.RemotePath = remote
		}
		out = append(out, sa)
	}
	return out, nil
}

// rowAttachments is what the sender must do for a turn row besides writing
// it: the images to put into its line and the files to place first.
// problem, when set, says why the row can never be delivered.
func (a *actor) rowAttachments(row store.OutboxEntry) (inl []inlineRef, files []fileRef, problem string, err error) {
	if row.Kind != kindTurn && row.Kind != kindSteer {
		return nil, nil, "", nil
	}
	it, err := a.store().GetItem(a.ctx, userItemID(a.id, row.ID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, "", nil
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("read item of %s: %w", row.ID, err)
	}
	var um agent.UserMessage
	if err := json.Unmarshal(it.Payload, &um); err != nil || len(um.Attachments) == 0 {
		return nil, nil, "", nil
	}
	for _, ref := range um.Attachments {
		at, err := a.store().GetAttachment(a.ctx, ref.ID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && at.ThreadID != a.id) {
			return nil, nil, reasonAttachPrefix + fmt.Sprintf("%q is no longer on the hub", ref.Name), nil
		}
		if err != nil {
			return nil, nil, "", fmt.Errorf("read attachment %s: %w", ref.ID, err)
		}
		if ref.Inline {
			inl = append(inl, inlineRef{placeholder: agent.InlinePlaceholder(msgOfItem(a.id, it.ID), at.ID), file: at.Path, size: at.Size, sha256: at.SHA256})
			continue
		}
		if at.RemotePath == "" {
			return nil, nil, reasonAttachPrefix + fmt.Sprintf("%q has no place on the machine", ref.Name), nil
		}
		files = append(files, fileRef{name: path.Base(at.RemotePath), file: at.Path, size: at.Size, sha256: at.SHA256})
	}
	return inl, files, "", nil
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
		quoted := []byte(`"` + in.placeholder + `"`)
		if bytes.Count(line, quoted) != 1 {
			return nil, fmt.Errorf("the line does not hold the image's place exactly once")
		}
		enc := make([]byte, 0, base64.StdEncoding.EncodedLen(len(data))+2)
		enc = append(enc, '"')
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

// placeFiles copies files to the thread's attachments directory on t and
// returns the names it placed. A file whose bytes on the hub no longer match
// what was uploaded is removed again and refused.
func placeFiles(ctx context.Context, att Attachments, t runner.Target, threadID string, files []fileRef) ([]string, error) {
	var placed []string
	for _, f := range files {
		r, err := att.Open(f.file)
		if err != nil {
			return placed, fmt.Errorf("%w%v", errAttachMissing, err)
		}
		h := sha256.New()
		err = att.Place(ctx, t, threadID, f.name, f.size, io.TeeReader(r, h))
		r.Close()
		if err != nil {
			return placed, err
		}
		placed = append(placed, f.name)
		if hex.EncodeToString(h.Sum(nil)) != f.sha256 {
			return placed, errAttachChanged
		}
	}
	return placed, nil
}

var errAttachMissing = errors.New("the stored file cannot be read: ")

// unplace removes placed files after their message was not written. It
// must happen even when the connection that placed them is gone.
func (a *actor) unplace(t runner.Target, names []string) {
	if len(names) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), time.Minute)
	defer cancel()
	for _, n := range names {
		if err := a.m.cfg.Attachments.Unplace(ctx, t, a.id, n); err != nil {
			a.m.cfg.Logf("threads: thread %s: remove an attachment of a message that was not sent: %v", a.id, err)
		}
	}
}
