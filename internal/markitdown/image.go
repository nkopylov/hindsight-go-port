package markitdown

func convertImageFile(j *job, f file) (string, error) {
	if j.Caption == nil {
		return "", nil
	}
	s, err := j.caption(f.mime, f.ext, f.data)
	if err != nil {
		return "", err
	}
	return "\n# Description:\n" + strip(s) + "\n", nil
}

// caption asks the image model, whose time does not count against the file's.
func (j *job) caption(mime, ext string, image []byte) (string, error) {
	if mime == "" {
		mime = GuessType("_dummy" + ext)
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	return j.Caption(j.outer, mime, image)
}
