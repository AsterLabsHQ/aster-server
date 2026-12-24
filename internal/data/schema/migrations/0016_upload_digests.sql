-- aster:phase=expand
-- A browser cannot hash a large file without loading it. The verification
-- computes the digest when the client leaves it out.
ALTER TABLE file_uploads ALTER COLUMN sha256 DROP NOT NULL;
ALTER TABLE file_uploads ADD CONSTRAINT file_uploads_verified_digest_check
    CHECK (state NOT IN ('verified','committed') OR sha256 IS NOT NULL) NOT VALID;
ALTER TABLE file_uploads VALIDATE CONSTRAINT file_uploads_verified_digest_check;
