// SPDX-License-Identifier: Apache-2.0
pragma solidity ^0.8.24;

import {ERC721} from "@openzeppelin/contracts/token/ERC721/ERC721.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";

/// @title ShopNFT
/// @notice The receipt stamps Shop3 sells over x402. Only the shop's wallet (the owner) can mint, and a
/// payment ID mints once, so a repeated mint call after a crash cannot create a second token.
contract ShopNFT is ERC721, Ownable {
    error PaymentAlreadyMinted(bytes32 paymentId);

    event Minted(uint256 indexed tokenId, bytes32 indexed paymentId, address indexed to, uint256 productId);

    /// @notice The id the next mint gets. Ids start at 1, so a zero in `tokenOfPayment` means "not minted".
    uint256 public nextTokenId = 1;
    /// @notice The token a payment bought; zero when the payment has not minted.
    mapping(bytes32 => uint256) public tokenOfPayment;
    /// @notice The catalog product a token was sold as, so metadata needs no database.
    mapping(uint256 => uint256) public productOf;

    string private baseUri;

    constructor(address shopWallet, string memory baseUri_) ERC721("Shop3 Receipt Stamp", "STAMP") Ownable(shopWallet) {
        baseUri = baseUri_;
    }

    /// @notice Mints one token for `paymentId` to `to`. Uses `_mint`, not `_safeMint`: the payment has already
    /// settled, so a delivery contract whose receiver hook reverts must not be able to block the order.
    function mint(address to, uint256 productId, bytes32 paymentId) external onlyOwner returns (uint256 tokenId) {
        if (tokenOfPayment[paymentId] != 0) revert PaymentAlreadyMinted(paymentId);
        tokenId = nextTokenId++;
        tokenOfPayment[paymentId] = tokenId;
        productOf[tokenId] = productId;
        _mint(to, tokenId);
        emit Minted(tokenId, paymentId, to, productId);
    }

    function _baseURI() internal view override returns (string memory) {
        return baseUri;
    }
}
