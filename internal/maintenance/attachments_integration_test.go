//go:build integration

package maintenance

import (
	"slices"
	"testing"
)

func TestAttachmentSweep(t *testing.T) {
	v := newEnv(t)
	bank := v.bank("sweep", "{}")
	v.exec(`INSERT INTO public.documents (id, bank_id, original_text) VALUES ('kept', $1, 'see ⟦hs-att:aaaaaaaaaaaa⟧')`, bank)
	add := func(doc, id string, days int) {
		v.exec(`INSERT INTO public.attachments (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, created_at)
			VALUES ($1::text, $2, $3::text, $3::text, 'image/png', 1, $1::text || '/' || $3::text, now() - make_interval(days => $4))`, bank, doc, id, days)
	}
	add("kept", "aaaaaaaaaaaa", 3)
	add("kept", "bbbbbbbbbbbb", 3)
	add("lost", "cccccccccccc", 3)
	add("lost", "dddddddddddd", 0)
	add("lost", "eeeeeeeeeeee", 30)
	left := func() []string {
		return v.strings(`SELECT short_id FROM public.attachments WHERE bank_id = $1 ORDER BY 1`, bank)
	}

	v.exec(`INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, created_at)
		VALUES (gen_random_uuid(), $1, 'retain', 'pending', now() - interval '4 days')`, bank)
	if err := v.loop().runAttachmentSweep(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got := left(); len(got) != 5 {
		t.Errorf("a retain is queued since before they were stored, left %v", got)
	}

	v.exec(`DELETE FROM public.async_operations WHERE bank_id = $1`, bank)
	if err := v.loop().runAttachmentSweep(v.ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := left(), []string{"aaaaaaaaaaaa", "dddddddddddd", "eeeeeeeeeeee"}; !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
}
