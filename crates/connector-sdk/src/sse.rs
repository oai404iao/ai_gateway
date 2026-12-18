//! Decodes one framed SSE event. Single-line payloads borrow the input.

use std::borrow::Cow;

#[derive(Default)]
pub struct SseFrame<'a> {
    pub event: Option<&'a [u8]>,
    pub id: Option<&'a [u8]>,
    pub data: Option<Cow<'a, [u8]>>,
}

impl<'a> SseFrame<'a> {
    #[must_use]
    pub fn decode(frame: &'a [u8]) -> Self {
        let mut decoded = Self::default();
        let mut cursor = 0;
        while let Some(line) = next_sse_line(frame, &mut cursor) {
            if line.is_empty() {
                break;
            }
            let Some((field, value)) = sse_field(line) else {
                continue;
            };
            match field {
                b"event" => decoded.event = Some(value),
                b"id" if !value.contains(&0) => decoded.id = Some(value),
                b"data" => match &mut decoded.data {
                    None => decoded.data = Some(Cow::Borrowed(value)),
                    Some(data) => {
                        let buf = data.to_mut();
                        buf.push(b'\n');
                        buf.extend_from_slice(value);
                    }
                },
                _ => {}
            }
        }
        decoded
    }
}

fn next_sse_line<'a>(bytes: &'a [u8], cursor: &mut usize) -> Option<&'a [u8]> {
    if *cursor == bytes.len() {
        return None;
    }
    let start = *cursor;
    let mut index = start;
    while index < bytes.len() {
        match bytes[index] {
            b'\r' => {
                *cursor = if bytes.get(index + 1) == Some(&b'\n') {
                    index + 2
                } else {
                    index + 1
                };
                return Some(&bytes[start..index]);
            }
            b'\n' => {
                *cursor = index + 1;
                return Some(&bytes[start..index]);
            }
            _ => index += 1,
        }
    }
    *cursor = bytes.len();
    Some(&bytes[start..])
}

fn sse_field(line: &[u8]) -> Option<(&[u8], &[u8])> {
    if line.first() == Some(&b':') {
        return None;
    }
    let (field, value) = match line.iter().position(|byte| *byte == b':') {
        Some(position) => (&line[..position], &line[position + 1..]),
        None => (line, &[][..]),
    };
    Some((field, value.strip_prefix(b" ").unwrap_or(value)))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn borrows_one_line_and_stops_at_the_frame_boundary() {
        let frame = SseFrame::decode(b":ping\r\nevent: seal\r\ndata:  done\r\n\r\ndata: ignored");
        assert_eq!(frame.event, Some(b"seal".as_slice()));
        assert!(matches!(frame.data, Some(Cow::Borrowed(b" done"))));
    }

    #[test]
    fn distinguishes_missing_and_empty_data_and_joins_lines() {
        assert!(SseFrame::decode(b":ping\n").data.is_none());
        let frame = SseFrame::decode(b"id: valid\rid: no\0\rdata\rdata: tail");
        assert_eq!(frame.id, Some(b"valid".as_slice()));
        assert_eq!(frame.data.as_deref(), Some(b"\ntail".as_slice()));
    }
}
