-- A knowledge bank with a document, its passages, page vectors, a staged passage and its files.
SET search_path = :"s", public;
SELECT 'tenants/' || :'s' || '/banks/kb''1/kb/' AS p \gset
ALTER TABLE kb_passages ALTER COLUMN embedding TYPE vector(8);
ALTER TABLE kb_passage_vectors ALTER COLUMN embedding TYPE vector(8);
INSERT INTO banks (bank_id, name, kind) VALUES ('kb''1', 'Handbook', 'knowledge'), ('kb2', 'No passages', 'knowledge');
INSERT INTO file_storage (storage_key, data) VALUES (:'p' || 'files/1/a.pdf', 'pdf'), (:'p' || 'media/d/1/0.png', 'png'), (:'p' || 'media/d/2/0.png', 'staged');
INSERT INTO kb_documents (bank_id, document_id, filename, content_type, media_type, content_hash, storage_key, status, passage_count, tags)
  VALUES ('kb''1', 'd', 'a.pdf', 'application/pdf', 'document', 'h', :'p' || 'files/1/a.pdf', 'ready', 3, '{team:a}');
INSERT INTO kb_passages (bank_id, document_id, idx, modality, text, page, media_key, embedding, search_vector)
  SELECT 'kb''1', 'd', i, 'image', 'Page ' || i || ' of the handbook', i, :'p' || 'media/d/1/0.png', ('[1,0,0,0,0,0,0,' || i || ']')::vector,
    to_tsvector('simple', 'Page ' || i || ' of the handbook') FROM generate_series(0, 2) i;
INSERT INTO kb_passage_vectors (bank_id, document_id, idx, role, n, embedding) SELECT 'kb''1', 'd', i, 'unit', 0, '[0,1,0,0,0,0,0,1]' FROM generate_series(0, 2) i;
INSERT INTO kb_staged_passages (bank_id, document_id, idx, modality, media_key, embedding) VALUES ('kb''1', 'd', 0, 'image', :'p' || 'media/d/2/0.png', '[1,2,3,4,5,6,7,8]');
