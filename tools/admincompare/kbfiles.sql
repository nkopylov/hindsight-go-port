-- A knowledge bank's document and page image, stored under the prefix of the bank alpha.
SET search_path = :"s", public;
SELECT 'tenants/' || :'s' || '/banks/alpha/kb/' AS p \gset
INSERT INTO file_storage (storage_key, data) VALUES (:'p' || 'files/1/a.pdf', 'pdf'), (:'p' || 'media/d/1/0.png', 'png'), (:'p' || 'media/d/2/0.png', 'staged');
INSERT INTO kb_documents (bank_id, document_id, content_type, media_type, content_hash, storage_key)
  VALUES ('alpha', 'd', 'pdf', 'application/pdf', 'h', :'p' || 'files/1/a.pdf');
INSERT INTO kb_passages (bank_id, document_id, idx, modality, media_key, embedding) VALUES ('alpha', 'd', 0, 'image', :'p' || 'media/d/1/0.png', '[1,2,3]');
INSERT INTO kb_staged_passages (bank_id, document_id, idx, modality, media_key, embedding) VALUES ('alpha', 'd', 0, 'image', :'p' || 'media/d/2/0.png', '[1,2,3]');
