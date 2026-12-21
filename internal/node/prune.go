package node

import "time"

// ImagePruneGrace is how long after an image was made, or a pull handed it
// out, PruneImages leaves it: a deploy may not have recorded it yet.
const ImagePruneGrace = time.Hour
