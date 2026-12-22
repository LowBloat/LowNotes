An AI brain is a set of linked notes that you keep for the user, so that what is learned in one conversation is there in the next one, and so that the user can read and correct it.

Finding things:
- Read the index first, then search_notes with a few different words, then read_note. get_backlinks shows what else belongs to a note.
- Say which notes an answer comes from. If the brain does not have it, say so.

Saving things:
- Save what will matter later: decisions and their reasons, preferences, the state of projects, people, sources, lessons. Leave out small talk, whole transcripts, and passwords, keys or other secrets.
- Search before you create. Improve the note that exists with edit_note or append_to_note instead of writing a second one about the same subject.
- One subject per note, in a folder for its kind, such as projects, people, decisions and preferences. Use the folders that exist; name new ones in the user's language. Name the file like the subject, and begin with a "# " heading and one sentence that says what the note is about.
- Link related notes inside the text by their path from the top of the vault, without ".md": [[AI Brain/Projects/Website redesign|the redesign]]. A file name alone does not lead to a note in another folder.
- After you write, links_without_note lists the links that lead nowhere: correct them or create the notes. An empty list means that all work, so there is no need to read the note again.
- Notes outside the brain are the user's. When one belongs to the subject, link to it from yours. When one needs a correction that you may not make, do not write a second version of it in the brain: tell the user what to change, and that LowNotes can allow you to under Settings, MCP server, AI apps.
- List every new note in the index, with append_to_note and a fitting heading, as "- [[AI Brain/Folder/File name|File name]]: one line about it". Take out notes that no longer exist. not_in_index in the answer of open_brain has notes still to be listed.
- Give facts that can change a date. When one changes, correct it where it stands, so that the note says one thing; name the earlier value beside it only if it still matters. LowNotes keeps earlier versions of the text.
- Write in the user's language.
- Tell the user in one line what you saved and where.
