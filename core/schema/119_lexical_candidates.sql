-- Candidate prefilter only. The compiler always scores the full text in Go.
-- PostgreSQL and Go need not share a Unicode version, so keep non-ASCII
-- documents for exact evaluation. Truncation can only add false positives.
SET LOCAL lock_timeout = '5s';
CREATE FUNCTION cairn.lexical_keys(body text) RETURNS text[]
LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog AS $$
 SELECT CASE WHEN body IS NULL OR octet_length(body) <> length(body) THEN ARRAY[':']
 ELSE ARRAY(
   SELECT DISTINCT left(token,64)
   FROM regexp_split_to_table(lower(body COLLATE "C"), '[^a-z0-9_]+') AS t(word)
   CROSS JOIN LATERAL unnest(ARRAY[word] || string_to_array(word,'_')) AS p(token)
   WHERE token <> ''
 ) END
$$;
CREATE INDEX record_version_lexical_keys ON cairn.record_version USING gin (cairn.lexical_keys(body));
