const config = {
    branches: ['main'],
    plugins: [
        '@semantic-release/commit-analyzer',
        '@semantic-release/release-notes-generator',
        // GoReleaser publishes the draft once it has every file.
        ['@semantic-release/github', { draftRelease: true }],
    ],
}

module.exports = config
