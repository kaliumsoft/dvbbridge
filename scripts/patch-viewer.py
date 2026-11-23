"""Enable DVB AC-3/E-AC-3 descriptors in the pinned mpegts.js 1.8.2 bundle.

Upstream parses these codecs but only selects their ATSC stream types.
Keep this narrowly scoped patch checked against the pinned distribution;
fail rather than silently produce an unpatched bundle after an upgrade.
"""
import sys
from pathlib import Path

path = Path(sys.argv[1])
source = path.read_text()
marker = '/* dvbbridge: DVB Dolby audio descriptors v1 */'
if marker in source:
    sys.exit(0)
patches = [
    # Descriptor tags 0x6a and 0x7a identify DVB AC-3 and enhanced AC-3.
    # Preserve the upstream policy of selecting the first audio track.
    ('if(5===y){var E=String.fromCharCode',
     'if(106===y&&!g){d.common_pids.ac3=f}else if(122===y&&!g){d.common_pids.eac3=f}else if(5===y){var E=String.fromCharCode'),
    # E-AC-3 must also count as audio when dispatching media information.
    ('d.common_pids.ac3||d.common_pids.opus||d.common_pids.mp3)&&(this.has_audio_=!0)',
     'd.common_pids.ac3||d.common_pids.eac3||d.common_pids.opus||d.common_pids.mp3)&&(this.has_audio_=!0)'),
]
for before, after in patches:
    if source.count(before) != 1:
        raise SystemExit('mpegts.js 1.8.2 patch mismatch; review the bundled player before upgrading')
    source = source.replace(before, after, 1)
path.write_text(marker + '\n' + source)
