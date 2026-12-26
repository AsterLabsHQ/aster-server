package searchtext

// FieldFileNames selects the names in an attachment field, one per line. It
// needs a work item as r and the array of file IDs as attachment.value.
const FieldFileNames = `(SELECT string_agg(file.original_name,E'\n' ORDER BY item.position)
	FROM jsonb_array_elements_text(attachment.value) WITH ORDINALITY AS item(id,position)
	JOIN file_uploads file ON (file.tenant_id,file.project_id,file.id)=(r.tenant_id,r.project_id,item.id::uuid))`

// CommentFileNames selects the names of the files of a comment, one per line.
const CommentFileNames = `(SELECT string_agg(file.original_name,E'\n' ORDER BY bound.position)
	FROM record_comment_files bound
	JOIN file_uploads file ON (file.tenant_id,file.project_id,file.id)=(bound.tenant_id,bound.project_id,bound.file_id)
	WHERE (bound.tenant_id,bound.project_id,bound.record_id,bound.comment_id)
		=(comment.tenant_id,comment.project_id,comment.record_id,comment.id))`
